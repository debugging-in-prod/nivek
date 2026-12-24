package overlaytwitch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

const (
	testUser     = 3
	testTwitchID = "1001"
	oldAccess    = "old-access"
	oldRefresh   = "old-refresh"
)

var testNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

type memStore struct {
	mu      sync.Mutex
	rows    map[int]StoredToken
	getErr  error
	swapErr error
}

func (m *memStore) Get(_ context.Context, userID int) (StoredToken, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.rows[userID]
	return t, ok, m.getErr
}

func (m *memStore) Put(_ context.Context, t StoredToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[t.UserID] = t
	return nil
}

func (m *memStore) Swap(_ context.Context, prev string, t StoredToken) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.swapErr != nil {
		return false, m.swapErr
	}
	if m.rows[t.UserID].AccessToken != prev {
		return false, nil
	}
	m.rows[t.UserID] = t
	return true, nil
}

// fakeTwitch accepts the access tokens in valid and turns refresh tokens into
// new pairs through onRefresh.
type fakeTwitch struct {
	mu        sync.Mutex
	valid     map[string]bool
	helix     []string // access token of each Helix call
	refreshes []string // refresh token of each exchange
	onRefresh func(w http.ResponseWriter, n int)
	onHelix   http.HandlerFunc
}

func (f *fakeTwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		f.mu.Lock()
		f.refreshes = append(f.refreshes, r.PostForm.Get("refresh_token"))
		n := len(f.refreshes)
		f.mu.Unlock()
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != "cid" || r.PostForm.Get("client_secret") != "csecret" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		f.onRefresh(w, n)
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.helix = append(f.helix, tok)
	ok := f.valid[tok]
	f.mu.Unlock()
	if !ok || r.Header.Get("Client-Id") != "cid" {
		reply(w, 401, `{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`)
		return
	}
	if f.onHelix != nil {
		f.onHelix(w, r)
		return
	}
	reply(w, 200, `{"data":[{"id":"42","login":"someone"}]}`)
}

func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// newPair answers a refresh with new-access-<n> / new-refresh-<n>.
func (f *fakeTwitch) newPair(w http.ResponseWriter, n int) {
	access := fmt.Sprintf("new-access-%d", n)
	f.mu.Lock()
	f.valid[access] = true
	f.mu.Unlock()
	reply(w, 200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"new-refresh-%d","expires_in":14400,"scope":["user:write:chat"],"token_type":"bearer"}`, access, n))
}

type fixture struct {
	svc    *nivekOverlayTwitchServiceImpl
	store  *memStore
	twitch *fakeTwitch
	logs   *bytes.Buffer
}

// newFixture has testUser signed in with oldAccess, expiring in expiresIn.
func newFixture(t *testing.T, expiresIn time.Duration, scopes ...string) *fixture {
	t.Helper()
	tw := &fakeTwitch{valid: map[string]bool{oldAccess: true}}
	tw.onRefresh = tw.newPair
	srv := httptest.NewServer(tw)
	t.Cleanup(srv.Close)
	logs := &bytes.Buffer{}
	logger := logrus.New()
	logger.SetOutput(logs)
	store := &memStore{rows: map[int]StoredToken{}}
	svc := NewServiceWithStore(store, logger, Config{
		ClientID: "cid", ClientSecret: "csecret",
		HelixURL: srv.URL, TokenURL: srv.URL + "/token",
		Now: func() time.Time { return testNow },
	}).(*nivekOverlayTwitchServiceImpl)
	if err := svc.SaveGrant(context.Background(), testUser, Grant{
		TwitchUserID: testTwitchID, AccessToken: oldAccess, RefreshToken: oldRefresh,
		Scopes: scopes, ExpiresIn: expiresIn,
	}); err != nil {
		t.Fatal(err)
	}
	return &fixture{svc: svc, store: store, twitch: tw, logs: logs}
}

func (f *fixture) lookup() error {
	_, err := f.svc.GetUser(context.Background(), testUser, "42", "")
	return err
}

func (f *fixture) stored(t *testing.T) session {
	t.Helper()
	s, err := f.svc.load(context.Background(), testUser)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantCode(t *testing.T, err error, code Code) *Error {
	t.Helper()
	var te *Error
	if !errors.As(err, &te) || te.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
	return te
}

func TestValidTokenIsUsedWithoutRefresh(t *testing.T) {
	f := newFixture(t, time.Hour)
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if len(f.twitch.refreshes) != 0 || len(f.twitch.helix) != 1 || f.twitch.helix[0] != oldAccess {
		t.Fatalf("refreshes=%v helix=%v", f.twitch.refreshes, f.twitch.helix)
	}
}

func TestExpiringTokenIsRefreshedFirstAndSaved(t *testing.T) {
	f := newFixture(t, refreshMargin)
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if got := f.twitch.helix; len(got) != 1 || got[0] != "new-access-1" {
		t.Fatalf("helix calls used %v, want only the new token", got)
	}
	s := f.stored(t)
	if s.accessToken != "new-access-1" || s.refreshToken != "new-refresh-1" || !s.expiresAt.Equal(testNow.Add(4*time.Hour)) || s.twitchUserID != testTwitchID {
		t.Fatalf("stored = %+v", s)
	}
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if got := f.twitch.refreshes; len(got) != 1 || got[0] != oldRefresh {
		t.Fatalf("refreshes = %v, want one with the old refresh token", got)
	}
}

func TestRejectedTokenIsRefreshedAndCallRepeated(t *testing.T) {
	f := newFixture(t, time.Hour)
	delete(f.twitch.valid, oldAccess)
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.twitch.helix, ","); got != oldAccess+",new-access-1" {
		t.Fatalf("helix calls = %s", got)
	}
}

func TestRefreshKeepsRefreshTokenAndScopesTwitchOmits(t *testing.T) {
	f := newFixture(t, 0, ScopeRaids)
	f.twitch.onRefresh = func(w http.ResponseWriter, _ int) {
		f.twitch.mu.Lock()
		f.twitch.valid["bare"] = true
		f.twitch.mu.Unlock()
		reply(w, 200, `{"access_token":"bare","expires_in":3600}`)
	}
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if s := f.stored(t); s.refreshToken != oldRefresh || len(s.scopes) != 1 || s.scopes[0] != ScopeRaids {
		t.Fatalf("stored = %+v", s)
	}
}

func TestStillRejectedAfterRefreshStopsAtOneRetry(t *testing.T) {
	f := newFixture(t, time.Hour)
	delete(f.twitch.valid, oldAccess)
	f.twitch.onRefresh = func(w http.ResponseWriter, _ int) {
		reply(w, 200, `{"access_token":"also-bad","refresh_token":"r","expires_in":3600}`)
	}
	wantCode(t, f.lookup(), CodeReauthRequired)
	if len(f.twitch.helix) != 2 || len(f.twitch.refreshes) != 1 {
		t.Fatalf("helix=%d refreshes=%d", len(f.twitch.helix), len(f.twitch.refreshes))
	}
}

func TestRefreshFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   Code
	}{
		{"revoked, as Twitch answers", 400, `{"status":400,"message":"Invalid refresh token"}`, CodeReauthRequired},
		{"revoked, as documented", 401, `{}`, CodeReauthRequired},
		{"bad client is not the streamer's fault", 400, `{"status":400,"message":"invalid client"}`, CodeUnavailable},
		{"bad client secret", 403, `{"status":403,"message":"invalid client secret"}`, CodeUnavailable},
		{"twitch down", 503, `oops`, CodeUnavailable},
		{"unreadable", 200, `{`, CodeUnavailable},
		{"no access token", 200, `{}`, CodeUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.twitch.onRefresh = func(w http.ResponseWriter, _ int) { reply(w, tc.status, tc.body) }
			wantCode(t, f.lookup(), tc.want)
			if len(f.twitch.helix) != 0 {
				t.Fatal("called Helix without a usable token")
			}
			if s := f.stored(t); s.accessToken != oldAccess || s.refreshToken != oldRefresh {
				t.Fatal("a failed refresh changed the stored token")
			}
		})
	}
}

func TestConcurrentCallsShareOneRefresh(t *testing.T) {
	f := newFixture(t, 0)
	var wg sync.WaitGroup
	errs := make([]error, 12)
	for i := range errs {
		wg.Go(func() { errs[i] = f.lookup() })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if n := len(f.twitch.refreshes); n != 1 {
		t.Fatalf("%d refreshes, want 1", n)
	}
}

// A sign-in that lands while a refresh is in flight must win, whether that
// refresh succeeds or fails.
func TestSignInDuringRefreshWins(t *testing.T) {
	for _, refreshOK := range []bool{true, false} {
		t.Run(fmt.Sprintf("refreshOK=%v", refreshOK), func(t *testing.T) {
			f := newFixture(t, 0)
			f.twitch.valid["signin-access"] = true
			f.twitch.onRefresh = func(w http.ResponseWriter, n int) {
				if err := f.svc.SaveGrant(context.Background(), testUser, Grant{
					TwitchUserID: testTwitchID, AccessToken: "signin-access", RefreshToken: "signin-refresh", ExpiresIn: time.Hour,
				}); err != nil {
					t.Error(err)
				}
				if refreshOK {
					f.twitch.newPair(w, n)
					return
				}
				reply(w, 400, `{"message":"Invalid refresh token"}`)
			}
			if err := f.lookup(); err != nil {
				t.Fatal(err)
			}
			if s := f.stored(t); s.accessToken != "signin-access" || s.refreshToken != "signin-refresh" {
				t.Fatalf("stored = %q/%q, want the sign-in's pair", s.accessToken, s.refreshToken)
			}
			if got := f.twitch.helix; len(got) != 1 || got[0] != "signin-access" {
				t.Fatalf("helix used %v", got)
			}
		})
	}
}

func TestRefreshSurvivesCallerHangingUp(t *testing.T) {
	f := newFixture(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	f.twitch.onRefresh = func(w http.ResponseWriter, n int) {
		cancel()
		f.twitch.newPair(w, n)
	}
	_, _ = f.svc.GetUser(ctx, testUser, "42", "")
	if s := f.stored(t); s.refreshToken != "new-refresh-1" {
		t.Fatalf("rotated refresh token lost: stored %q", s.refreshToken)
	}
}

func TestSaveFailureStillServesTheCall(t *testing.T) {
	f := newFixture(t, 0)
	f.store.swapErr = errors.New("db down")
	if err := f.lookup(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logs.String(), "db down") {
		t.Fatal("save failure not logged")
	}
}

func TestNoUsableStoredToken(t *testing.T) {
	t.Run("never signed in since tokens are stored", func(t *testing.T) {
		f := newFixture(t, time.Hour)
		_, err := f.svc.GetUser(context.Background(), 99, "42", "")
		wantCode(t, err, CodeReauthRequired)
	})
	t.Run("client secret rotated", func(t *testing.T) {
		f := newFixture(t, time.Hour)
		f.svc.sealer, _ = newSealer("another-secret")
		wantCode(t, f.lookup(), CodeReauthRequired)
	})
	t.Run("storage failure is internal, not a sign-in problem", func(t *testing.T) {
		f := newFixture(t, time.Hour)
		f.store.getErr = errors.New("db down")
		err := f.lookup()
		var te *Error
		if err == nil || errors.As(err, &te) {
			t.Fatalf("err = %v, want an internal error", err)
		}
	})
	t.Run("no client secret", func(t *testing.T) {
		logger := logrus.New()
		logger.SetOutput(io.Discard)
		svc := NewServiceWithStore(&memStore{rows: map[int]StoredToken{}}, logger, Config{})
		if _, err := svc.GetUser(context.Background(), testUser, "42", ""); err == nil {
			t.Fatal("want an error")
		}
		if err := svc.SaveGrant(context.Background(), testUser, Grant{TwitchUserID: "1", AccessToken: "a", RefreshToken: "r"}); err == nil {
			t.Fatal("stored a token unsealed")
		}
	})
}

func TestSaveGrantRefusesIncomplete(t *testing.T) {
	f := newFixture(t, time.Hour)
	for _, g := range []Grant{
		{AccessToken: "a", RefreshToken: "r"},
		{TwitchUserID: "1", RefreshToken: "r"},
		{TwitchUserID: "1", AccessToken: "a"},
	} {
		if err := f.svc.SaveGrant(context.Background(), testUser, g); err == nil {
			t.Errorf("accepted %+v", g)
		}
	}
	if f.stored(t).accessToken != oldAccess {
		t.Fatal("an incomplete grant replaced the stored one")
	}
}

// Every scoped call is refused before reaching Twitch when the scope was not
// granted, and maps Twitch's own missing-scope 401 without a refresh.
func TestMissingScope(t *testing.T) {
	on := true
	calls := map[string]func(NivekOverlayTwitchService) error{
		ScopeChatWrite: func(s NivekOverlayTwitchService) error {
			_, err := s.SendChat(context.Background(), testUser, "hi", "")
			return err
		},
		ScopeAnnouncements: func(s NivekOverlayTwitchService) error {
			_, err := s.SendAnnouncement(context.Background(), testUser, "hi", "")
			return err
		},
		ScopeShoutouts: func(s NivekOverlayTwitchService) error {
			return s.SendShoutout(context.Background(), testUser, "42")
		},
		ScopeRaids: func(s NivekOverlayTwitchService) error {
			_, err := s.StartRaid(context.Background(), testUser, "42")
			return err
		},
		ScopeBroadcast: func(s NivekOverlayTwitchService) error {
			_, err := s.SetTitle(context.Background(), testUser, "t")
			return err
		},
		ScopeRedemptionsRead: func(s NivekOverlayTwitchService) error {
			_, err := s.ListRewards(context.Background(), testUser, false)
			return err
		},
		ScopeRedemptionsManage: func(s NivekOverlayTwitchService) error {
			_, err := s.UpdateReward(context.Background(), testUser, "abc", RewardUpdate{IsEnabled: &on})
			return err
		},
	}
	for _, scope := range RequiredScopes() {
		call, ok := calls[scope]
		if !ok {
			t.Errorf("no call covers scope %s", scope)
			continue
		}
		t.Run(scope, func(t *testing.T) {
			var others []string
			for _, s := range RequiredScopes() {
				if s != scope {
					others = append(others, s)
				}
			}
			f := newFixture(t, time.Hour, others...)
			if te := wantCode(t, call(f.svc), CodeMissingScope); te.Scope != scope {
				t.Fatalf("scope = %q", te.Scope)
			}
			if len(f.twitch.helix) != 0 {
				t.Fatal("called Twitch without the scope")
			}

			f = newFixture(t, time.Hour, scope)
			f.twitch.onHelix = func(w http.ResponseWriter, _ *http.Request) {
				reply(w, 401, `{"status":401,"message":"Missing scope: `+scope+`"}`)
			}
			if te := wantCode(t, call(f.svc), CodeMissingScope); te.Scope != scope {
				t.Fatalf("scope = %q", te.Scope)
			}
			if len(f.twitch.refreshes) != 0 {
				t.Fatal("refreshed for a missing scope")
			}
		})
	}
}

func TestTwitchErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		want   Code
	}{
		{400, CodeRejected}, {422, CodeRejected}, {403, CodeForbidden}, {404, CodeNotFound},
		{409, CodeConflict}, {429, CodeRateLimited}, {500, CodeUnavailable}, {503, CodeUnavailable}, {302, CodeUnavailable},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := newFixture(t, time.Hour, ScopeRaids)
			f.twitch.onHelix = func(w http.ResponseWriter, _ *http.Request) {
				reply(w, tc.status, `{"message":"Twitch says\nno to `+oldAccess+`"}`)
			}
			_, err := f.svc.StartRaid(context.Background(), testUser, "42")
			te := wantCode(t, err, tc.want)
			if tc.want != CodeUnavailable && te.Message != "Twitch says no to [redacted]" {
				t.Errorf("message = %q", te.Message)
			}
			if strings.Contains(err.Error(), oldAccess) {
				t.Errorf("error leaks the token: %v", err)
			}
			if len(f.twitch.helix) != 1 {
				t.Errorf("%d calls: a failed action must not be repeated", len(f.twitch.helix))
			}
		})
	}
}

func TestRetryAfterOnlyWhenBucketEmpty(t *testing.T) {
	for remaining, want := range map[string]time.Duration{"0": 30 * time.Second, "12": 0, "": 0} {
		f := newFixture(t, time.Hour)
		f.twitch.onHelix = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Ratelimit-Remaining", remaining)
			w.Header().Set("Ratelimit-Reset", fmt.Sprint(testNow.Add(30*time.Second).Unix()))
			reply(w, 429, `{"message":"Too Many Requests"}`)
		}
		if te := wantCode(t, f.lookup(), CodeRateLimited); te.RetryAfter != want {
			t.Errorf("remaining %q: RetryAfter = %v, want %v", remaining, te.RetryAfter, want)
		}
	}
}

func TestSeal(t *testing.T) {
	s, err := newSealer("csecret")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.seal("tok", 1, "access")
	b, _ := s.seal("tok", 1, "access")
	if a == b || strings.Contains(a, "tok") {
		t.Fatalf("sealed values %q, %q", a, b)
	}
	if got, err := s.open(a, 1, "access"); err != nil || got != "tok" {
		t.Fatalf("open = %q, %v", got, err)
	}
	for name, open := range map[string]func() (string, error){
		"another user":   func() (string, error) { return s.open(a, 2, "access") },
		"another column": func() (string, error) { return s.open(a, 1, "refresh") },
		"tampered":       func() (string, error) { return s.open(a[:len(a)-2]+"AA", 1, "access") },
		"plaintext":      func() (string, error) { return s.open("tok", 1, "access") },
		"truncated":      func() (string, error) { return s.open("v1:AAAA", 1, "access") },
	} {
		if got, err := open(); !errors.Is(err, errUnseal) || got != "" {
			t.Errorf("%s: open = %q, %v", name, got, err)
		}
	}
	if _, err := newSealer(""); err == nil {
		t.Error("accepted an empty secret")
	}
}

func TestChatLine(t *testing.T) {
	long := strings.Repeat("é", MaxMessageLen+50)
	cases := []struct{ name, in, want string }{
		{"plain", "hello there", "hello there"},
		{"newlines and tabs", "Do not watch\n\t the ADS.", "Do not watch the ADS."},
		{"slash command", "/ban someone", "ban someone"},
		{"dot command after space", " . /.timeout x", "timeout x"},
		{"bot trigger stays", "!so someone", "!so someone"},
		{"exactly the cap", long[:MaxMessageLen*2], long[:MaxMessageLen*2]},
		{"cut", long, long[:(MaxMessageLen-1)*2] + "…"},
	}
	for _, tc := range cases {
		if got, err := chatLine(tc.in); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
	}
	for _, in := range []string{"", " \n ", "/", "./."} {
		_, err := chatLine(in)
		wantCode(t, err, CodeInvalidRequest)
	}
}
