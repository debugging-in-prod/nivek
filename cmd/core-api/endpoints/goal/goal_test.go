package goal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// memGoals is an in-memory bitsgoals.Store (one active goal per channel) that
// is also the GoalManager's reader and relay. ChangeGoal runs the change on
// itself and "appends" a goal event when emit is true, like the real relay.
// InTx is never called (nil embedded interface).
type memGoals struct {
	bitsgoals.Store

	mu        sync.Mutex
	active    map[string]bitsgoals.Goal
	nextID    int64
	top       []bitsgoals.Contributor
	failRead  bool
	changes   int
	seq       int64
	lastEvent overlayrelay.Event
}

func newMemGoals() *memGoals { return &memGoals{active: map[string]bitsgoals.Goal{}} }

func (m *memGoals) CreateGoal(_ context.Context, ch, title string, target int64, key string) (bitsgoals.Goal, error) {
	if _, ok := m.active[ch]; ok {
		return bitsgoals.Goal{}, bitsgoals.ErrActiveGoalExists
	}
	m.nextID++
	g := bitsgoals.Goal{ID: m.nextID, ChannelTwitchID: ch, Title: title, Target: target, EffectKey: key, Status: bitsgoals.StatusActive}
	m.active[ch] = g
	return g, nil
}

func (m *memGoals) Cancel(_ context.Context, ch string) (bitsgoals.Goal, error) {
	g, ok := m.active[ch]
	if !ok {
		return bitsgoals.Goal{}, bitsgoals.ErrNoActiveGoal
	}
	delete(m.active, ch)
	g.Status = bitsgoals.StatusCancelled
	return g, nil
}

func (m *memGoals) GetActive(_ context.Context, ch string) (bitsgoals.Goal, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.active[ch]
	return g, ok, nil
}

func (m *memGoals) TopContributors(context.Context, int64, int) ([]bitsgoals.Contributor, error) {
	return m.top, nil
}

func (m *memGoals) GetDisplay(_ context.Context, ch string, _ time.Time) (bitsgoals.Goal, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRead {
		return bitsgoals.Goal{}, false, errors.New("db down: secret detail")
	}
	g, ok := m.active[ch]
	return g, ok, nil
}

func (m *memGoals) HasActiveDevice(string) (bool, error) { return true, nil }

func (m *memGoals) ChangeGoal(ctx context.Context, _ string, emit bool, change overlayrelay.GoalChange) (overlayrelay.GoalChangeResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, err := change(ctx, m)
	if err != nil {
		return overlayrelay.GoalChangeResult{}, err
	}
	m.changes++
	res := overlayrelay.GoalChangeResult{Goal: g}
	if emit {
		payload, _ := json.Marshal(overlayrelay.NewGoalPayload(g))
		m.seq++
		res.Event = overlayrelay.Event{UserId: 1, Seq: m.seq, TwitchMessageId: overlayrelay.GoalChangeMessageID(g),
			Kind: overlayrelay.KindGoal, Payload: payload}
		res.Appended = true
	}
	return res, nil
}

// AddToGoal is not reachable from the dashboard endpoints (manual adds are
// the bot's !goal add only).
func (m *memGoals) AddToGoal(context.Context, bitsgoals.AddRequest, bool, func(error)) (overlayrelay.GoalAddResult, error) {
	return overlayrelay.GoalAddResult{}, errors.New("memGoals: AddToGoal not used by the dashboard")
}

type recPusher struct {
	mu     sync.Mutex
	frames []overlayrelay.ServerFrame
}

func (p *recPusher) Push(_ int, f overlayrelay.ServerFrame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frames = append(p.frames, f)
}

func quietLogger() logrus.FieldLogger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

type rig struct {
	goals  *memGoals
	pusher *recPusher
	get    echo.HandlerFunc
	create echo.HandlerFunc
	cancel echo.HandlerFunc
}

func newRig() *rig {
	goals, pusher := newMemGoals(), &recPusher{}
	mgr := overlayrelay.NewGoalManager(goals, goals, pusher, overlayrelay.NewKeyedMutex(), quietLogger())
	return &rig{
		goals: goals, pusher: pusher,
		get:    getGoalHandler(mgr, time.Now, quietLogger()),
		create: createGoalHandler(mgr, quietLogger()),
		cancel: cancelGoalHandler(mgr, quietLogger()),
	}
}

func strPtr(s string) *string { return &s }

// call runs h as user (nil: no session user, as if the middleware were
// bypassed) and returns the recorder.
func call(t *testing.T, h echo.HandlerFunc, method, body string, user *userlib.User) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/goal", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	if user != nil {
		c.Set("user", user)
	}
	if err := h(c); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return rec
}

func TestGoalDashboardLifecycle(t *testing.T) {
	r := newRig()
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}

	rec := call(t, r.get, http.MethodGet, "", alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"goal":null,"top":[]}` {
		t.Fatalf("empty status = %d %s", rec.Code, rec.Body)
	}

	// The body's channel field (if any) is ignored: the session decides.
	rec = call(t, r.create, http.MethodPost, `{"target":500,"effect_key":" Chaos ","title":"  Chaos   Mode ","channel_twitch_id":"999"}`, alice)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var created bitsgoals.CreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Status != bitsgoals.CreateStatusCreated || created.Goal == nil ||
		created.Goal.ChannelTwitchID != "111" || created.Goal.EffectKey != "chaos" || created.Goal.Title != "Chaos Mode" {
		t.Fatalf("created = %+v", created)
	}
	if len(r.pusher.frames) != 1 || r.pusher.frames[0].Event.TwitchMessageId != overlayrelay.GoalChangeMessageID(*created.Goal) {
		t.Fatalf("create frames = %+v", r.pusher.frames)
	}

	r.goals.top = []bitsgoals.Contributor{{ChatterTwitchID: "5", ChatterLogin: "bob", Bits: 50}}
	rec = call(t, r.get, http.MethodGet, "", alice)
	var status bitsgoals.StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if rec.Code != http.StatusOK || status.Goal == nil || status.Goal.ID != created.Goal.ID || len(status.Top) != 1 {
		t.Fatalf("status = %d %+v", rec.Code, status)
	}

	rec = call(t, r.create, http.MethodPost, `{"target":900,"effect_key":"x","title":"Second"}`, alice)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second create = %d %s", rec.Code, rec.Body)
	}

	rec = call(t, r.cancel, http.MethodDelete, "", alice)
	var cancelled bitsgoals.CancelResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cancelled)
	if rec.Code != http.StatusOK || cancelled.Status != bitsgoals.CancelStatusDone || cancelled.Goal.Status != bitsgoals.StatusCancelled {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	if len(r.pusher.frames) != 2 || r.pusher.frames[1].Event.TwitchMessageId != overlayrelay.GoalChangeMessageID(*cancelled.Goal) {
		t.Fatalf("cancel frames = %+v", r.pusher.frames)
	}

	rec = call(t, r.cancel, http.MethodDelete, "", alice)
	if rec.Code != http.StatusNotFound || len(r.pusher.frames) != 2 {
		t.Fatalf("cancel with none = %d %s, frames %d", rec.Code, rec.Body, len(r.pusher.frames))
	}
}

func TestGoalDashboardRejects(t *testing.T) {
	noTwitch := &userlib.User{Id: 2}
	blankTwitch := &userlib.User{Id: 3, TwitchID: strPtr("  ")}
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}
	body := `{"target":500,"effect_key":"chaos","title":"Chaos"}`

	for _, tc := range []struct {
		name   string
		user   *userlib.User
		method string
		body   string
		want   int
	}{
		{"get no user", nil, http.MethodGet, "", http.StatusUnauthorized},
		{"create no user", nil, http.MethodPost, body, http.StatusUnauthorized},
		{"cancel no user", nil, http.MethodDelete, "", http.StatusUnauthorized},
		{"get no twitch", noTwitch, http.MethodGet, "", http.StatusForbidden},
		{"create no twitch", noTwitch, http.MethodPost, body, http.StatusForbidden},
		{"cancel blank twitch", blankTwitch, http.MethodDelete, "", http.StatusForbidden},
		{"bad target", alice, http.MethodPost, `{"target":0,"effect_key":"chaos","title":"Chaos"}`, http.StatusBadRequest},
		{"bad effect", alice, http.MethodPost, `{"target":5,"effect_key":"no spaces","title":"Chaos"}`, http.StatusBadRequest},
		{"blank title", alice, http.MethodPost, `{"target":5,"effect_key":"chaos","title":"  "}`, http.StatusBadRequest},
		{"bad json", alice, http.MethodPost, `{`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			h := map[string]echo.HandlerFunc{http.MethodGet: r.get, http.MethodPost: r.create, http.MethodDelete: r.cancel}[tc.method]
			rec := call(t, h, tc.method, tc.body, tc.user)
			if rec.Code != tc.want {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if r.goals.changes != 0 || len(r.pusher.frames) != 0 {
				t.Fatalf("rejected request changed state: changes %d frames %d", r.goals.changes, len(r.pusher.frames))
			}
		})
	}
}

// TestGoalDashboardScopedToSessionChannel: another broadcaster can neither see
// nor cancel alice's goal.
func TestGoalDashboardScopedToSessionChannel(t *testing.T) {
	r := newRig()
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}
	mallory := &userlib.User{Id: 9, TwitchID: strPtr("999")}

	if rec := call(t, r.create, http.MethodPost, `{"target":500,"effect_key":"chaos","title":"Chaos"}`, alice); rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	if rec := call(t, r.get, http.MethodGet, "", mallory); strings.TrimSpace(rec.Body.String()) != `{"goal":null,"top":[]}` {
		t.Fatalf("mallory sees %s", rec.Body)
	}
	if rec := call(t, r.cancel, http.MethodDelete, `{"channel_twitch_id":"111"}`, mallory); rec.Code != http.StatusNotFound {
		t.Fatalf("mallory cancel = %d %s", rec.Code, rec.Body)
	}
	if _, ok := r.goals.active["111"]; !ok {
		t.Fatal("alice's goal was cancelled by another user")
	}
}

func TestGoalDashboard5xxHidesDetail(t *testing.T) {
	r := newRig()
	r.goals.failRead = true
	rec := call(t, r.get, http.MethodGet, "", &userlib.User{Id: 1, TwitchID: strPtr("111")})
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
}

// TestGoalRoutesRegisteredAuthenticated guards register.go: the dashboard
// goal routes are session-only, never public or bot-HMAC.
func TestGoalRoutesRegisteredAuthenticated(t *testing.T) {
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		`e\.GET\(apilib\.GetGoal,`,
		`e\.POST\(apilib\.PostGoal,`,
		`e\.DELETE\(apilib\.DeleteGoal,`,
	} {
		re := regexp.MustCompile(`(?m)^\s*` + route + `.*, authenticated\)\s*$`)
		if !re.Match(src) {
			t.Errorf("register.go must register %s with authenticated", route)
		}
	}
}
