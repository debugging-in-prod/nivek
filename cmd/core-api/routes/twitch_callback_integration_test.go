//go:build integration

// Runs the Twitch OAuth callback against a real Postgres (the CI
// "db-migrations" job), bound by the real RegisterRoutes, with Twitch replaced
// by a local httptest server. It covers failed and successful sign-ins and
// that the callback runs the same channel points subscription sync as the
// currency settings save.
//
//	go test -tags integration ./cmd/core-api/routes/ -run Integration
package routes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/endpoints/overlay"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/config"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/jwt"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/upper/db/v4"
)

const (
	itFrontend        = "https://panel.test"
	itOverlayCallback = "https://core-api.test/api/overlay/eventsub"
	itGoodCode        = "good-code"
	itProfileFailCode = "profile-fails"
	itUserToken       = "user-token"
	itRefreshToken    = "user-refresh-token"
	itBadProfileToken = "bad-profile-token"
)

// itNivek is a NivekService with Postgres, a logger, an empty common config
// and core-api config. Any other method panics via the nil embedded interface.
type itNivek struct {
	nivek.NivekService
	pg     conman.PostgresConnectionManager
	logger *logrus.Logger
	cfg    coreconfig.CoreAPIConfig
}

func (s itNivek) Postgres() conman.PostgresConnectionManager { return s.pg }
func (s itNivek) Logger() *logrus.Logger                     { return s.logger }
func (s itNivek) CustomConfig() any                          { return s.cfg }
func (s itNivek) CommonConfig() config.Config                { return config.Config{} }

// fakeTwitch stands in for id.twitch.tv and api.twitch.tv and records every
// EventSub subscription create.
type fakeTwitch struct {
	profileID string

	mu      sync.Mutex
	creates []subCreate
}

type subCreate struct {
	Type      string
	Broadcast string
	Callback  string
}

func (f *fakeTwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/oauth2/token":
		_ = r.ParseForm()
		switch {
		case r.PostForm.Get("grant_type") == "client_credentials":
			_, _ = io.WriteString(w, `{"access_token":"app-token","expires_in":3600,"token_type":"bearer"}`)
		case r.PostForm.Get("code") == itGoodCode:
			_, _ = io.WriteString(w, `{"access_token":"`+itUserToken+`","refresh_token":"`+itRefreshToken+`","scope":["user:write:chat"],"expires_in":3600,"token_type":"bearer"}`)
		case r.PostForm.Get("code") == itProfileFailCode:
			_, _ = io.WriteString(w, `{"access_token":"`+itBadProfileToken+`","expires_in":3600,"token_type":"bearer"}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"status":400,"message":"Invalid authorization code","error":"invalid_grant"}`)
		}
	case r.Method == http.MethodGet && r.URL.Path == "/helix/users":
		if r.Header.Get("Authorization") != "Bearer "+itUserToken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":%q,"login":"it_cb_%s","display_name":"It_Cb_%s"}]}`, f.profileID, f.profileID, f.profileID)
	case r.Method == http.MethodPost && r.URL.Path == "/helix/eventsub/subscriptions":
		var body struct {
			Type      string `json:"type"`
			Condition struct {
				BroadcasterUserID string `json:"broadcaster_user_id"`
			} `json:"condition"`
			Transport struct {
				Callback string `json:"callback"`
			} `json:"transport"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.creates = append(f.creates, subCreate{body.Type, body.Condition.BroadcasterUserID, body.Transport.Callback})
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, `{"data":[{"id":"sub-%d","status":"webhook_callback_verification_pending","type":%q}]}`, time.Now().UnixNano(), body.Type)
	case r.Method == http.MethodGet && r.URL.Path == "/helix/eventsub/subscriptions":
		_, _ = io.WriteString(w, `{"data":[],"pagination":{}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeTwitch) redemptionCreates() []subCreate {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []subCreate
	for _, c := range f.creates {
		if c.Type == overlayrelay.SubTypeRedemption {
			out = append(out, c)
		}
	}
	return out
}

// waitRedemptionCreates waits until the fake has recorded n redemption
// subscription creates (the sync runs in the background).
func (f *fakeTwitch) waitRedemptionCreates(t *testing.T, n int) []subCreate {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := f.redemptionCreates()
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// twitchRedirect sends requests for the Twitch hosts to the fake and refuses
// every other host, so the test never reaches the real Twitch.
type twitchRedirect struct {
	target *url.URL
	inner  http.RoundTripper
}

func (t twitchRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	switch r.URL.Host {
	case "id.twitch.tv", "api.twitch.tv":
		r = r.Clone(r.Context())
		r.URL.Scheme = t.target.Scheme
		r.URL.Host = t.target.Host
		r.Host = t.target.Host
		return t.inner.RoundTrip(r)
	case t.target.Host:
		return t.inner.RoundTrip(r)
	}
	return nil, errors.New("test transport: unexpected host " + r.URL.Host)
}

type cbFixture struct {
	t        *testing.T
	sess     db.Session
	twitch   *fakeTwitch
	server   *httptest.Server
	clientNC *http.Client // does not follow redirects
}

func newCBFixture(t *testing.T) *cbFixture {
	t.Helper()
	// A throwaway per-run signing key, never a real secret.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JWT_SECRET", hex.EncodeToString(key))
	t.Setenv("CORE_API_ALERT_WEBHOOK", "")

	tag := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	fake := &fakeTwitch{profileID: "98" + tag}
	twitchSrv := httptest.NewServer(fake)
	t.Cleanup(twitchSrv.Close)
	target, _ := url.Parse(twitchSrv.URL)

	// The callback and the EventSub client build their own http.Client with
	// the default transport. Route Twitch to the fake for this test only. The
	// test server and client below use their own transport.
	orig := http.DefaultTransport
	inner := orig.(*http.Transport).Clone()
	http.DefaultTransport = twitchRedirect{target: target, inner: inner}
	t.Cleanup(func() { http.DefaultTransport = orig })

	logger := logrus.New()
	logger.SetOutput(io.Discard)
	opts := *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection]
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.channel_currency_settings WHERE channel_twitch_id = $1`, fake.profileID)
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE twitch_id = $1`, fake.profileID)
	})

	svc := itNivek{pg: mgr, logger: logger, cfg: coreconfig.CoreAPIConfig{
		TwitchClientID:             "it-client-id",
		TwitchClientSecret:         "it-client-secret",
		TwitchRedirectURI:          "https://core-api.test/api/auth/twitch/callback",
		FrontendBaseURL:            itFrontend,
		OverlayEventSubSecret:      "it-overlay-eventsub-secret",
		OverlayEventSubCallbackURL: itOverlayCallback,
		// TwitchEventSubCallbackURL stays empty, so a new user's bot
		// subscriptions are skipped and only the channel points sync
		// creates subscriptions.
	}}

	e := echo.New()
	RegisterRoutes(svc, e.Group("/api"), overlay.NewSubscriptionLocks(), overlayrelay.NewEnabledSubscriptions())
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	return &cbFixture{
		t:      t,
		sess:   sess,
		twitch: fake,
		server: srv,
		clientNC: &http.Client{
			Transport: inner,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// callback calls the OAuth callback with the given query and, when
// stateCookie is non-empty, the state cookie.
func (f *cbFixture) callback(query url.Values, stateCookie string) *http.Response {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.server.URL+"/api"+apilib.GetTwitchCallback+"?"+query.Encode(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if stateCookie != "" {
		req.AddCookie(&http.Cookie{Name: "twitch_oauth_state", Value: stateCookie})
	}
	resp, err := f.clientNC.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

func (f *cbFixture) userRows() int {
	f.t.Helper()
	row, err := f.sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM nivek.users WHERE twitch_id = $1`, f.twitch.profileID)
	if err != nil {
		f.t.Fatal(err)
	}
	var n int
	if err := row.Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func cookieNamed(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func landingError(t *testing.T, resp *http.Response) string {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != itFrontend+"/auth/landing" {
		t.Fatalf("redirect = %s, want the landing page", resp.Header.Get("Location"))
	}
	return loc.Query().Get("error")
}

// TestIntegrationTwitchCallback: every failed sign-in redirects to the landing
// page with its reason, clears the session, creates no user and never runs the
// sign-in hook. A successful sign-in creates the user, issues a session,
// redirects without an error and runs the channel points subscription sync
// for the broadcaster's Twitch ID; the currency settings save runs the same
// sync.
func TestIntegrationTwitchCallback(t *testing.T) {
	f := newCBFixture(t)

	// The broadcaster already has a channel points reward configured, so the
	// sync creates the redemption subscription on the overlay callback.
	if _, err := f.sess.SQL().ExecContext(context.Background(),
		`INSERT INTO nivek.channel_currency_settings (channel_twitch_id, channel_points_reward_id) VALUES ($1, $2)`,
		f.twitch.profileID, "11111111-2222-3333-4444-555555555555"); err != nil {
		t.Fatal(err)
	}

	failures := []struct {
		name   string
		query  url.Values
		cookie string
		reason string
	}{
		{"access denied", url.Values{"error": {"access_denied"}}, "", "access_denied"},
		{"provider error", url.Values{"error": {"server_error"}}, "", "provider_error"},
		{"missing code", url.Values{"state": {"st"}}, "st", "missing_code_or_state"},
		{"missing state cookie", url.Values{"code": {itGoodCode}, "state": {"st"}}, "", "missing_state_cookie"},
		{"state mismatch", url.Values{"code": {itGoodCode}, "state": {"st-a"}}, "st-b", "state_mismatch"},
		{"token exchange failed", url.Values{"code": {"bad-code"}, "state": {"st"}}, "st", "token_exchange_failed"},
		{"profile fetch failed", url.Values{"code": {itProfileFailCode}, "state": {"st"}}, "st", "profile_fetch_failed"},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.callback(tc.query, tc.cookie)
			if got := landingError(t, resp); got != tc.reason {
				t.Fatalf("landing error = %q, want %q", got, tc.reason)
			}
			if c := cookieNamed(resp, jwt.SessionCookieName); c == nil || c.Value != "" || c.MaxAge >= 0 {
				t.Fatalf("session cookie = %+v, want it cleared", c)
			}
		})
	}
	if n := f.userRows(); n != 0 {
		t.Fatalf("failed sign-ins created %d user rows", n)
	}

	resp := f.callback(url.Values{"code": {itGoodCode}, "state": {"ok-state"}}, "ok-state")
	if got := landingError(t, resp); got != "" {
		t.Fatalf("landing error = %q, want none", got)
	}
	sessionCookie := cookieNamed(resp, jwt.SessionCookieName)
	csrfCookie := cookieNamed(resp, jwt.CSRFCookieName)
	if sessionCookie == nil || sessionCookie.Value == "" || csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatalf("session cookies not issued: session=%+v csrf=%+v", sessionCookie, csrfCookie)
	}
	if n := f.userRows(); n != 1 {
		t.Fatalf("successful sign-in left %d user rows, want 1", n)
	}

	// The sign-in stored the broadcaster's token for the overlay, sealed.
	row, err := f.sess.SQL().QueryRowContext(context.Background(), `
		SELECT t.twitch_user_id, t.access_token, t.refresh_token, t.scopes
		  FROM nivek.twitch_user_token t JOIN nivek.users u ON u.id = t.user_id
		 WHERE u.twitch_id = $1`, f.twitch.profileID)
	if err != nil {
		t.Fatal(err)
	}
	var twitchID, access, refresh, scopes string
	if err := row.Scan(&twitchID, &access, &refresh, &scopes); err != nil {
		t.Fatalf("stored token: %v", err)
	}
	if twitchID != f.twitch.profileID || scopes != "user:write:chat" {
		t.Fatalf("stored token for %q with scopes %q", twitchID, scopes)
	}
	if strings.Contains(access+refresh, itUserToken) || strings.Contains(access+refresh, itRefreshToken) {
		t.Fatal("Twitch token stored in plaintext")
	}

	// The sign-in ran the channel points sync for exactly this broadcaster;
	// none of the failed sign-ins (all earlier) ran it.
	want := subCreate{overlayrelay.SubTypeRedemption, f.twitch.profileID, itOverlayCallback}
	got := f.twitch.waitRedemptionCreates(t, 1)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("redemption creates after sign-in = %+v, want [%+v]", got, want)
	}

	// The currency settings save with the session the callback issued runs
	// the same sync.
	body := `{"unit_name":"coins","start_balance":100,"slots_bet":10,"slots_odds":20,"slots_payout":200,` +
		`"slots_enabled":true,"channel_points_reward_id":"11111111-2222-3333-4444-555555555555","channel_points_per_coin":50}`
	req, err := http.NewRequest(http.MethodPut, f.server.URL+"/api"+apilib.PutCurrencySettings, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(jwt.CSRFHeaderName, csrfCookie.Value)
	req.AddCookie(sessionCookie)
	req.AddCookie(csrfCookie)
	putResp, err := f.clientNC.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("currency save = %d %s", putResp.StatusCode, putBody)
	}
	got = f.twitch.waitRedemptionCreates(t, 2)
	if len(got) != 2 || got[1] != want {
		t.Fatalf("redemption creates after save = %+v, want a second %+v", got, want)
	}
}
