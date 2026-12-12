//go:build integration

// Runs the dashboard Bits goal endpoints end to end against a real Postgres
// (the CI "db-migrations" job): the real session JWT middleware (cookie +
// CSRF), the real user lookup, the shared overlayrelay.GoalManager, the
// bitsgoals store and the overlay relay log.
//
//	go test -tags integration ./cmd/core-api/endpoints/goal/ -run Integration
package goal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/jwt"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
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
	relay  overlayrelay.Service
	server *httptest.Server
	jwtSvc *jwt.Service
	tag    string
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

	relay := overlayrelay.NewService(svc)
	registry := overlayrelay.NewRegistry()
	locks := overlayrelay.NewKeyedMutex()

	// Bound exactly as routes/register.go binds them.
	e := echo.New()
	g := e.Group("/api")
	authenticated := nivekmiddleware.NewJWTMiddleware(svc).Middleware()
	g.GET(apilib.GetGoal, NewGetGoalEndpoint(svc, relay, registry, locks), authenticated)
	g.POST(apilib.PostGoal, NewCreateGoalEndpoint(svc, relay, registry, locks), authenticated)
	g.DELETE(apilib.DeleteGoal, NewCancelGoalEndpoint(svc, relay, registry, locks), authenticated)
	server := httptest.NewServer(e)
	t.Cleanup(server.Close)

	return &itFixture{
		t: t, sess: sess, relay: relay, server: server, jwtSvc: jwt.NewJWTService(svc),
		tag: fmt.Sprint(time.Now().UnixNano() % 1_000_000_000),
	}
}

// user inserts a users row (twitchID "" = no linked Twitch account) and
// removes it, its goals and its relay rows afterwards.
func (f *itFixture) user(name, twitchID string) *userlib.User {
	f.t.Helper()
	ctx := context.Background()
	var tid any
	if twitchID != "" {
		tid = twitchID
	}
	login := "it_dash_" + name + "_" + f.tag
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
			_, _ = f.sess.SQL().ExecContext(ctx, `DELETE FROM nivek.bits_goal_contribution
				 WHERE goal_id IN (SELECT id FROM nivek.bits_goal WHERE channel_twitch_id = $1)`, twitchID)
			_, _ = f.sess.SQL().ExecContext(ctx, `DELETE FROM nivek.bits_goal WHERE channel_twitch_id = $1`, twitchID)
		}
		// overlay_device / overlay_event rows cascade with the user.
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
	req, err := http.NewRequest(method, f.server.URL+"/api"+apilib.GetGoal, strings.NewReader(body))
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

func (f *itFixture) goalRows(twitchID string) int {
	f.t.Helper()
	row, err := f.sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM nivek.bits_goal WHERE channel_twitch_id = $1`, twitchID)
	if err != nil {
		f.t.Fatal(err)
	}
	var n int
	if err := row.Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

const createBody = `{"target":500,"effect_key":"Chaos","title":"Chaos  Mode"}`

// TestIntegrationGoalDashboardAuthRejections: no session, a forged session, a
// missing CSRF header and a user with no linked Twitch account are all
// refused before anything is written.
func TestIntegrationGoalDashboardAuthRejections(t *testing.T) {
	f := newITFixture(t)
	aliceID := "97" + f.tag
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
		{"create unauthenticated", http.MethodPost, nil, false, http.StatusUnauthorized},
		{"cancel unauthenticated", http.MethodDelete, nil, false, http.StatusUnauthorized},
		{"get forged session", http.MethodGet, &forged, false, http.StatusUnauthorized},
		{"create forged session", http.MethodPost, &forged, true, http.StatusUnauthorized},
		{"create without csrf", http.MethodPost, &aliceSession, false, http.StatusForbidden},
		{"cancel without csrf", http.MethodDelete, &aliceSession, false, http.StatusForbidden},
		{"get no twitch account", http.MethodGet, &nobodySession, false, http.StatusForbidden},
		{"create no twitch account", http.MethodPost, &nobodySession, true, http.StatusForbidden},
		{"cancel no twitch account", http.MethodDelete, &nobodySession, true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := ""
			if tc.method == http.MethodPost {
				body = createBody
			}
			if code, resp := f.do(tc.method, tc.s, tc.withCSRF, body); code != tc.want {
				t.Fatalf("status = %d %s, want %d", code, resp, tc.want)
			}
		})
	}
	if n := f.goalRows(aliceID); n != 0 {
		t.Fatalf("rejected requests created %d goals", n)
	}
}

// TestIntegrationGoalDashboardLifecycle: the broadcaster creates, views (with
// top contributors) and cancels their goal; create and cancel append the
// same "goal" relay frames as !goal; another broadcaster can neither see nor
// cancel it, and their own create lands on their own channel.
func TestIntegrationGoalDashboardLifecycle(t *testing.T) {
	f := newITFixture(t)
	ctx := context.Background()
	aliceID, malloryID := "97"+f.tag, "98"+f.tag
	alice := f.user("alice", aliceID)
	mallory := f.user("mallory", malloryID)
	aliceSession, mallorySession := f.login(alice), f.login(mallory)

	// An active overlay device, so goal changes are written to the relay log.
	if _, _, err := f.relay.CreateDevice(alice.Id, "it"); err != nil {
		t.Fatal(err)
	}

	if code, body := f.do(http.MethodGet, &aliceSession, false, ""); code != http.StatusOK || strings.TrimSpace(body) != `{"goal":null,"top":[]}` {
		t.Fatalf("empty status = %d %s", code, body)
	}

	// Create: the body cannot pick the channel.
	code, body := f.do(http.MethodPost, &aliceSession, true, `{"target":500,"effect_key":"Chaos","title":"Chaos  Mode","channel_twitch_id":"`+malloryID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("create = %d %s", code, body)
	}
	created := decode[bitsgoals.CreateResponse](t, body)
	if created.Status != bitsgoals.CreateStatusCreated || created.Goal == nil || created.Goal.ChannelTwitchID != aliceID ||
		created.Goal.EffectKey != "chaos" || created.Goal.Title != "Chaos Mode" || created.Goal.Target != 500 {
		t.Fatalf("created = %s", body)
	}
	if n := f.goalRows(malloryID); n != 0 {
		t.Fatalf("create wrote %d goals to the body's channel", n)
	}
	goal := *created.Goal

	if code, body := f.do(http.MethodPost, &aliceSession, true, `{"target":900,"effect_key":"x","title":"Second"}`); code != http.StatusConflict {
		t.Fatalf("second create = %d %s", code, body)
	}
	if code, body := f.do(http.MethodPost, &aliceSession, true, `{"target":0,"effect_key":"x","title":"Bad"}`); code != http.StatusBadRequest {
		t.Fatalf("invalid create = %d %s", code, body)
	}

	// Contributions, counted the way ingest counts them.
	store := bitsgoals.NewStore(f.sess)
	for i, c := range []struct {
		id, login string
		bits      int64
	}{{"1", "amy", 50}, {"2", "ben", 120}, {bitsgoals.AnonymousChatterID, "", 90}, {"3", "cat", 10}} {
		err := store.InTx(ctx, func(tx bitsgoals.Tx) error {
			_, err := tx.AddContribution(bitsgoals.Contribution{GoalID: goal.ID, SourceEventID: fmt.Sprintf("it-dash-%s-%d", f.tag, i),
				ChatterTwitchID: c.id, ChatterLogin: c.login, Bits: c.bits, Source: bitsgoals.SourceCheer})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	code, body = f.do(http.MethodGet, &aliceSession, false, "")
	status := decode[bitsgoals.StatusResponse](t, body)
	if code != http.StatusOK || status.Goal == nil || status.Goal.ID != goal.ID || status.Goal.Current != 270 || len(status.Top) != 3 ||
		status.Top[0].ChatterLogin != "ben" || !status.Top[1].Anonymous || status.Top[2].ChatterLogin != "amy" {
		t.Fatalf("status = %d %s", code, body)
	}

	// Another broadcaster: sees nothing of alice's, cannot cancel it.
	if code, body := f.do(http.MethodGet, &mallorySession, false, ""); code != http.StatusOK || strings.TrimSpace(body) != `{"goal":null,"top":[]}` {
		t.Fatalf("mallory status = %d %s", code, body)
	}
	if code, body := f.do(http.MethodDelete, &mallorySession, true, `{"channel_twitch_id":"`+aliceID+`"}`); code != http.StatusNotFound {
		t.Fatalf("mallory cancel = %d %s", code, body)
	}
	if active, found, err := store.GetActive(ctx, aliceID); err != nil || !found || active.ID != goal.ID {
		t.Fatalf("alice's goal after mallory's cancel: %+v %v %v", active, found, err)
	}
	if code, body := f.do(http.MethodPost, &mallorySession, true, createBody); code != http.StatusOK {
		t.Fatalf("mallory create = %d %s", code, body)
	} else if g := decode[bitsgoals.CreateResponse](t, body).Goal; g == nil || g.ChannelTwitchID != malloryID {
		t.Fatalf("mallory create = %s", body)
	}

	// Cancel.
	code, body = f.do(http.MethodDelete, &aliceSession, true, "")
	cancelled := decode[bitsgoals.CancelResponse](t, body)
	if code != http.StatusOK || cancelled.Status != bitsgoals.CancelStatusDone || cancelled.Goal == nil ||
		cancelled.Goal.ID != goal.ID || cancelled.Goal.Status != bitsgoals.StatusCancelled {
		t.Fatalf("cancel = %d %s", code, body)
	}
	if code, body := f.do(http.MethodDelete, &aliceSession, true, ""); code != http.StatusNotFound {
		t.Fatalf("second cancel = %d %s", code, body)
	}

	// The relay log holds exactly the frames !goal writes for a create and a
	// cancel (same ids, kind and payload), around B2's progress frames.
	events, err := f.relay.EventsAfter(alice.Id, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var changes []overlayrelay.Event
	for _, e := range events {
		if e.Kind == overlayrelay.KindGoal && (strings.HasSuffix(e.TwitchMessageId, ":active") || strings.HasSuffix(e.TwitchMessageId, ":cancelled")) {
			changes = append(changes, e)
		}
	}
	if len(changes) != 2 {
		t.Fatalf("goal change frames = %+v", changes)
	}
	activeWant := goal
	cancelWant := *cancelled.Goal
	for i, want := range []bitsgoals.Goal{activeWant, cancelWant} {
		e := changes[i]
		var p overlayrelay.GoalPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if e.Kind != overlayrelay.KindGoal || e.TwitchMessageId != overlayrelay.GoalChangeMessageID(want) || p != overlayrelay.NewGoalPayload(want) {
			t.Fatalf("frame %d = %+v payload %+v, want id %s payload %+v", i, e, p, overlayrelay.GoalChangeMessageID(want), overlayrelay.NewGoalPayload(want))
		}
	}
}
