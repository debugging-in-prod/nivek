//go:build integration

// Runs the dashboard Currency & Slots settings endpoints against a real
// Postgres (the CI "db-migrations" job) behind the real session JWT
// middleware (cookie + CSRF) and the real user lookup, bound exactly as
// routes/register.go binds them. Mirrors goal_integration_test.go.
//
//	go test -tags integration ./cmd/core-api/endpoints/currency/ -run Integration
package currency

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/jwt"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
	"github.com/upper/db/v4"
)

// pgOnlyNivek is a NivekService with only Postgres, a logger and no custom
// config. Any other method panics via the nil embedded interface.
type pgOnlyNivek struct {
	nivek.NivekService
	pg     conman.PostgresConnectionManager
	logger *logrus.Logger
}

func (p pgOnlyNivek) Postgres() conman.PostgresConnectionManager { return p.pg }
func (p pgOnlyNivek) Logger() *logrus.Logger                     { return p.logger }
func (p pgOnlyNivek) CustomConfig() any                          { return nil }

// session is a signed-in browser: its cookies and CSRF token.
type session struct {
	cookies []*http.Cookie
	csrf    string
}

type itFixture struct {
	t      *testing.T
	sess   db.Session
	server *httptest.Server
	jwtSvc *jwt.Service
	tag    string

	hookMu sync.Mutex
	hooked []string // channels passed to the save hook
}

func newITFixture(t *testing.T) *itFixture {
	t.Helper()
	// A throwaway per-run signing key: the real middleware validates against
	// it. Never a real secret, never logged.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JWT_SECRET", hex.EncodeToString(key))

	logger := logrus.New()
	logger.SetOutput(io.Discard)
	opts := *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection]
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	svc := pgOnlyNivek{pg: mgr, logger: logger}

	f := &itFixture{t: t, sess: sess, jwtSvc: jwt.NewJWTService(svc), tag: fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)}

	// Bound exactly as routes/register.go binds them; the save hook (the
	// overlay subscription sync in production) is recorded instead.
	e := echo.New()
	g := e.Group("/api")
	authenticated := nivekmiddleware.NewJWTMiddleware(svc).Middleware()
	g.GET(apilib.GetCurrencySettings, NewGetSettingsEndpoint(svc), authenticated)
	g.PUT(apilib.PutCurrencySettings, NewPutSettingsEndpoint(svc, func(ch string) {
		f.hookMu.Lock()
		defer f.hookMu.Unlock()
		f.hooked = append(f.hooked, ch)
	}), authenticated)
	f.server = httptest.NewServer(e)
	t.Cleanup(f.server.Close)
	return f
}

func (f *itFixture) hookCalls() []string {
	f.hookMu.Lock()
	defer f.hookMu.Unlock()
	return append([]string(nil), f.hooked...)
}

// user inserts a users row (twitchID "" = no linked Twitch account) and
// removes it and its settings row afterwards.
func (f *itFixture) user(name, twitchID string) *userlib.User {
	f.t.Helper()
	ctx := context.Background()
	var tid any
	if twitchID != "" {
		tid = twitchID
	}
	login := "it_cur_" + name + "_" + f.tag
	row, err := f.sess.SQL().QueryRowContext(ctx,
		`INSERT INTO nivek.users (twitch_id, twitch_login, twitch_display_name) VALUES ($1, $2, $2) RETURNING id`, tid, login)
	if err != nil {
		f.t.Fatal(err)
	}
	var id int
	if err := row.Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		if twitchID != "" {
			_, _ = f.sess.SQL().ExecContext(ctx, `DELETE FROM nivek.channel_currency_settings WHERE channel_twitch_id = $1`, twitchID)
		}
		_, _ = f.sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE id = $1`, id)
	})
	u := &userlib.User{Id: id}
	if twitchID != "" {
		u.TwitchID = &twitchID
	}
	return u
}

// login mints a real session for u, as the OAuth callback does.
func (f *itFixture) login(u *userlib.User) session {
	f.t.Helper()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
	if err := f.jwtSvc.NewSession(c, u); err != nil {
		f.t.Fatal(err)
	}
	s := session{cookies: rec.Result().Cookies()}
	for _, ck := range s.cookies {
		if ck.Name == jwt.CSRFCookieName {
			s.csrf = ck.Value
		}
	}
	if len(s.cookies) != 2 || s.csrf == "" {
		f.t.Fatalf("session cookies = %d, csrf set = %v", len(s.cookies), s.csrf != "")
	}
	return s
}

// do sends a request; s nil = no session. withCSRF adds the double-submit
// header the dashboard sends on unsafe methods.
func (f *itFixture) do(method string, s *session, withCSRF bool, body string) (int, string) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.server.URL+"/api"+apilib.GetCurrencySettings, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if s != nil {
		for _, ck := range s.cookies {
			req.AddCookie(ck)
		}
		if withCSRF {
			req.Header.Set(jwt.CSRFHeaderName, s.csrf)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (f *itFixture) settingsRows(twitchID string) int {
	f.t.Helper()
	row, err := f.sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM nivek.channel_currency_settings WHERE channel_twitch_id = $1`, twitchID)
	if err != nil {
		f.t.Fatal(err)
	}
	var n int
	if err := row.Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestIntegrationCurrencySettingsAuthRejections: no session, a forged
// session, a missing CSRF header and a user with no linked Twitch account are
// all refused by the real middleware / session check before anything is
// written or the subscription hook runs. A valid session then reads and saves,
// proving the rejections are the middleware's and not a broken fixture.
func TestIntegrationCurrencySettingsAuthRejections(t *testing.T) {
	f := newITFixture(t)
	aliceID := "96" + f.tag
	alice := f.user("alice", aliceID)
	nobody := f.user("notwitch", "")
	aliceSession := f.login(alice)
	nobodySession := f.login(nobody)
	forged := session{cookies: []*http.Cookie{
		{Name: jwt.SessionCookieName, Value: "not.a.jwt"},
		{Name: jwt.CSRFCookieName, Value: "x"},
	}, csrf: "x"}

	for _, tc := range []struct {
		name     string
		method   string
		s        *session
		withCSRF bool
		want     int
	}{
		{"get unauthenticated", http.MethodGet, nil, false, http.StatusUnauthorized},
		{"put unauthenticated", http.MethodPut, nil, false, http.StatusUnauthorized},
		{"put unauthenticated with csrf header only", http.MethodPut, &session{csrf: "x"}, true, http.StatusUnauthorized},
		{"get forged session", http.MethodGet, &forged, false, http.StatusUnauthorized},
		{"put forged session", http.MethodPut, &forged, true, http.StatusUnauthorized},
		{"put without csrf", http.MethodPut, &aliceSession, false, http.StatusForbidden},
		{"get no twitch account", http.MethodGet, &nobodySession, false, http.StatusForbidden},
		{"put no twitch account", http.MethodPut, &nobodySession, true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := ""
			if tc.method == http.MethodPut {
				body = validBody
			}
			if code, resp := f.do(tc.method, tc.s, tc.withCSRF, body); code != tc.want {
				t.Fatalf("status = %d %s, want %d", code, resp, tc.want)
			}
		})
	}
	if n := f.settingsRows(aliceID); n != 0 {
		t.Fatalf("rejected requests wrote %d settings rows", n)
	}
	if calls := f.hookCalls(); len(calls) != 0 {
		t.Fatalf("rejected requests ran the save hook: %v", calls)
	}

	// The same session with CSRF is accepted.
	if code, resp := f.do(http.MethodGet, &aliceSession, false, ""); code != http.StatusOK || !strings.Contains(resp, `"configured":false`) {
		t.Fatalf("valid get = %d %s", code, resp)
	}
	if code, resp := f.do(http.MethodPut, &aliceSession, true, validBody); code != http.StatusOK || !strings.Contains(resp, `"channel_points_reward_id":"abc-123_DEF"`) {
		t.Fatalf("valid put = %d %s", code, resp)
	}
	if n := f.settingsRows(aliceID); n != 1 {
		t.Fatalf("valid put wrote %d rows", n)
	}
	if calls := f.hookCalls(); len(calls) != 1 || calls[0] != aliceID {
		t.Fatalf("save hook calls = %v, want [%s]", calls, aliceID)
	}
}
