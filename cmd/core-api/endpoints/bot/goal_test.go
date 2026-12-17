package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// fakeGoalStore is an in-memory goalStore with canned errors. It is also the
// bitsgoals.Store fakeGoalRelay hands to a GoalChange (InTx is never called
// and would panic through the nil embedded interface).
type fakeGoalStore struct {
	bitsgoals.Store

	mu sync.Mutex

	display      bitsgoals.Goal
	displayFound bool
	displayErr   error
	since        time.Time

	top    []bitsgoals.Contributor
	topErr error
	limits []int

	createErr error
	created   []bitsgoals.CreateRequest

	active      bitsgoals.Goal
	activeFound bool
	activeErr   error

	cancelErr error
	cancelled []string
}

func (f *fakeGoalStore) CreateGoal(_ context.Context, ch, title string, target int64, key string) (bitsgoals.Goal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, bitsgoals.CreateRequest{ChannelTwitchID: ch, Title: title, Target: target, EffectKey: key})
	if f.createErr != nil {
		return bitsgoals.Goal{}, f.createErr
	}
	return bitsgoals.Goal{ID: 7, ChannelTwitchID: ch, Title: title, Target: target, EffectKey: key, Status: bitsgoals.StatusActive}, nil
}

func (f *fakeGoalStore) GetActive(context.Context, string) (bitsgoals.Goal, bool, error) {
	return f.active, f.activeFound, f.activeErr
}

func (f *fakeGoalStore) Cancel(_ context.Context, ch string) (bitsgoals.Goal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, ch)
	if f.cancelErr != nil {
		return bitsgoals.Goal{}, f.cancelErr
	}
	g := f.active
	g.Status = bitsgoals.StatusCancelled
	return g, nil
}

func (f *fakeGoalStore) TopContributors(_ context.Context, _ int64, limit int) ([]bitsgoals.Contributor, error) {
	f.limits = append(f.limits, limit)
	return f.top, f.topErr
}

func (f *fakeGoalStore) GetDisplay(_ context.Context, _ string, since time.Time) (bitsgoals.Goal, bool, error) {
	f.since = since
	return f.display, f.displayFound, f.displayErr
}

// fakeGoalRelay is a goalRelay that runs the change on store and, like
// overlayrelay's ChangeGoal, "appends" a goal event only when the change
// succeeded and emit is true. By default the broadcaster has an active
// overlay device.
type fakeGoalRelay struct {
	store *fakeGoalStore

	mu        sync.Mutex
	noDevice  bool
	deviceErr error
	// appendErr is reported as GoalChangeResult.EmitErr (the change still
	// commits), like a failed append in the real transaction.
	appendErr error
	emits     []bool
	seq       int64
	// adds and seen record AddToGoal calls and counted message ids.
	adds []bitsgoals.AddRequest
	seen map[string]bool
}

func (f *fakeGoalRelay) HasActiveDevice(string) (bool, error) {
	if f.deviceErr != nil {
		return false, f.deviceErr
	}
	return !f.noDevice, nil
}

func (f *fakeGoalRelay) ChangeGoal(ctx context.Context, _ string, emit bool, change overlayrelay.GoalChange) (overlayrelay.GoalChangeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emits = append(f.emits, emit)
	g, err := change(ctx, f.store)
	if err != nil {
		return overlayrelay.GoalChangeResult{}, err
	}
	res := overlayrelay.GoalChangeResult{Goal: g}
	if !emit {
		return res, nil
	}
	if f.appendErr != nil {
		res.EmitErr = f.appendErr
		return res, nil
	}
	payload, err := json.Marshal(overlayrelay.NewGoalPayload(g))
	if err != nil {
		return overlayrelay.GoalChangeResult{}, err
	}
	f.seq++
	res.Event = overlayrelay.Event{UserId: 7, Seq: f.seq, TwitchMessageId: overlayrelay.GoalChangeMessageID(g),
		Kind: overlayrelay.KindGoal, Payload: payload}
	res.Appended = true
	return res, nil
}

// AddToGoal models overlayrelay's AddToGoal on store's active goal: no active
// goal is ErrNoActiveGoal, a repeated message id is not counted, and a counted
// add "appends" a goal event (plus goal_unlocked for the add that reaches the
// target) when emit is true. The unlocked goal stops being active, so later
// adds see no active goal.
func (f *fakeGoalRelay) AddToGoal(_ context.Context, req bitsgoals.AddRequest, emit bool, _ func(error)) (overlayrelay.GoalAddResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emits = append(f.emits, emit)
	f.adds = append(f.adds, req)
	s := f.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	// A counted message is a replay whatever the goal's status is now
	// (bitsgoals.AddManual's Tx.CountedGoal check).
	if f.seen[req.MessageID] {
		return overlayrelay.GoalAddResult{Result: bitsgoals.AddResult{Goal: s.active}}, nil
	}
	if !s.activeFound {
		return overlayrelay.GoalAddResult{}, fmt.Errorf("manual add: %w", bitsgoals.ErrNoActiveGoal)
	}
	f.seen[req.MessageID] = true
	g := s.active
	g.Current += req.Bits
	res := overlayrelay.GoalAddResult{Result: bitsgoals.AddResult{Goal: g, Counted: true}}
	if g.Current >= g.Target {
		g.Status = bitsgoals.StatusUnlocked
		res.Result.Goal, res.Result.JustUnlocked = g, true
		s.activeFound = false
	}
	s.active = g
	if !emit {
		return res, nil
	}
	payload, _ := json.Marshal(overlayrelay.NewGoalPayload(g))
	f.seq++
	res.Events = append(res.Events, overlayrelay.Event{UserId: 7, Seq: f.seq, TwitchMessageId: overlayrelay.GoalMessageID(g),
		Kind: overlayrelay.KindGoal, Payload: payload})
	if res.Result.JustUnlocked {
		up, _ := json.Marshal(overlayrelay.NewGoalUnlockedPayload(g, bitsgoals.Contributor{}, false))
		f.seq++
		res.Events = append(res.Events, overlayrelay.Event{UserId: 7, Seq: f.seq, TwitchMessageId: overlayrelay.GoalUnlockedMessageID(g),
			Kind: overlayrelay.KindGoalUnlocked, Payload: up})
	}
	return res, nil
}

// goalCreate and goalCancel build the handlers over store with a default
// fakeGoalRelay (active device) and a recording pusher.
func goalCreate(store *fakeGoalStore) (echo.HandlerFunc, *fakeGoalRelay, *fakePusher) {
	relay, pusher := &fakeGoalRelay{store: store}, &fakePusher{}
	return postGoalCreateHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), relay, pusher
}

func goalCancel(store *fakeGoalStore) (echo.HandlerFunc, *fakeGoalRelay, *fakePusher) {
	relay, pusher := &fakeGoalRelay{store: store}, &fakePusher{}
	return postGoalCancelHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), relay, pusher
}

// statusManager builds a GoalManager over store for the read-only status
// handler (the relay and pusher are never used by Status).
func statusManager(store *fakeGoalStore) *overlayrelay.GoalManager {
	return overlayrelay.NewGoalManager(store, &fakeGoalRelay{store: store}, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())
}

// goalFrame returns the single pushed frame's goal payload.
func goalFrame(t *testing.T, pusher *fakePusher) (overlayrelay.Event, overlayrelay.GoalPayload) {
	t.Helper()
	if len(pusher.frames) != 1 {
		t.Fatalf("pushed %d frames, want 1", len(pusher.frames))
	}
	f := pusher.frames[0]
	if f.Type != overlayrelay.MsgEvent || f.Event == nil || f.Event.Kind != overlayrelay.KindGoal {
		t.Fatalf("frame = %+v", f)
	}
	var p overlayrelay.GoalPayload
	if err := json.Unmarshal(f.Event.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return *f.Event, p
}

var goalNow = time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return out
}

func TestGoalStatusHandler(t *testing.T) {
	t.Parallel()
	active := bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 250, Status: bitsgoals.StatusActive, EffectKey: "chaos"}
	top := []bitsgoals.Contributor{
		{ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 120},
		{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 90, Anonymous: true},
	}

	t.Run("active with top", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{display: active, displayFound: true, top: top}
		rec := serve(getGoalStatusHandler(statusManager(store), func() time.Time { return goalNow }, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		got := decodeJSON[bitsgoals.StatusResponse](t, rec)
		if got.Goal == nil || got.Goal.ID != 9 || got.Goal.Current != 250 || fmt.Sprint(got.Top) != fmt.Sprint(top) {
			t.Fatalf("body = %+v", got)
		}
		if !strings.Contains(rec.Body.String(), `"anonymous":true`) {
			t.Fatalf("anonymous flag missing from JSON: %s", rec.Body)
		}
		if !store.since.Equal(goalNow.Add(-overlayrelay.GoalStateUnlockedWindow)) {
			t.Fatalf("unlocked window since = %v", store.since)
		}
		if len(store.limits) != 1 || store.limits[0] != bitsgoals.ChatTopContributors {
			t.Fatalf("top limits = %v", store.limits)
		}
	})

	t.Run("recently unlocked skips top", func(t *testing.T) {
		t.Parallel()
		unlocked := active
		unlocked.Status, unlocked.Current = bitsgoals.StatusUnlocked, 520
		store := &fakeGoalStore{display: unlocked, displayFound: true, top: top}
		rec := serve(getGoalStatusHandler(statusManager(store), time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		got := decodeJSON[bitsgoals.StatusResponse](t, rec)
		if rec.Code != http.StatusOK || got.Goal == nil || got.Goal.Status != bitsgoals.StatusUnlocked || got.Top == nil || len(got.Top) != 0 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(store.limits) != 0 {
			t.Fatal("top contributors queried for an unlocked goal")
		}
	})

	t.Run("none", func(t *testing.T) {
		t.Parallel()
		rec := serve(getGoalStatusHandler(statusManager(&fakeGoalStore{}), time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"goal":null,"top":[]}` {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
	})

	t.Run("bad channel", func(t *testing.T) {
		t.Parallel()
		h := getGoalStatusHandler(statusManager(&fakeGoalStore{}), time.Now, quietLogger())
		for _, target := range []string{"/", "/?channel_twitch_id=" + strings.Repeat("9", bitsgoals.MaxIDLen+1)} {
			if rec := serve(h, http.MethodGet, target, ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d", target, rec.Code)
			}
		}
	})

	t.Run("errors are 500 without detail", func(t *testing.T) {
		t.Parallel()
		for name, store := range map[string]*fakeGoalStore{
			"display": {displayErr: errors.New("pq: secret detail")},
			"top":     {display: active, displayFound: true, topErr: errors.New("pq: secret detail")},
		} {
			rec := serve(getGoalStatusHandler(statusManager(store), time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body)
			}
		}
	})
}

func TestGoalCreateHandler(t *testing.T) {
	t.Parallel()
	body := `{"channel_twitch_id":"9","target":500,"effect_key":" Chaos ","title":"  Chaos\nMode "}`

	t.Run("created, input normalised, active frame pushed", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		h, relay, pusher := goalCreate(store)
		rec := serve(h, http.MethodPost, "/", body)
		got := decodeJSON[bitsgoals.CreateResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusCreated || got.Goal == nil || got.Goal.Title != "Chaos Mode" {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		want := bitsgoals.CreateRequest{ChannelTwitchID: "9", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"}
		if len(store.created) != 1 || store.created[0] != want {
			t.Fatalf("store got %+v", store.created)
		}
		if len(relay.emits) != 1 || !relay.emits[0] {
			t.Fatalf("emits = %v", relay.emits)
		}
		ev, p := goalFrame(t, pusher)
		if ev.TwitchMessageId != "goal:7:active" || pusher.users[0] != 7 {
			t.Fatalf("event = %+v, user %v", ev, pusher.users)
		}
		if p != (overlayrelay.GoalPayload{ID: 7, Title: "Chaos Mode", Current: 0, Target: 500, Status: bitsgoals.StatusActive, EffectKey: "chaos"}) {
			t.Fatalf("payload = %+v", p)
		}
	})

	t.Run("already active returns that goal, pushes nothing", func(t *testing.T) {
		t.Parallel()
		active := bitsgoals.Goal{ID: 3, Title: "Old", Target: 500, Current: 250, Status: bitsgoals.StatusActive}
		store := &fakeGoalStore{createErr: fmt.Errorf("create: %w", bitsgoals.ErrActiveGoalExists), active: active, activeFound: true}
		h, _, pusher := goalCreate(store)
		rec := serve(h, http.MethodPost, "/", body)
		got := decodeJSON[bitsgoals.CreateResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusExists || got.Goal == nil || got.Goal.Current != 250 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(pusher.frames) != 0 {
			t.Fatalf("pushed %d frames for a no-op create", len(pusher.frames))
		}
	})

	t.Run("no active overlay device pushes nothing", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		relay, pusher := &fakeGoalRelay{store: store, noDevice: true}, &fakePusher{}
		h := postGoalCreateHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger())
		rec := serve(h, http.MethodPost, "/", body)
		if rec.Code != http.StatusOK || decodeJSON[bitsgoals.CreateResponse](t, rec).Status != bitsgoals.CreateStatusCreated {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(relay.emits) != 1 || relay.emits[0] || len(pusher.frames) != 0 {
			t.Fatalf("emits = %v, pushed %d", relay.emits, len(pusher.frames))
		}
	})

	t.Run("device lookup failure fails open", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		relay, pusher := &fakeGoalRelay{store: store, deviceErr: errors.New("db down")}, &fakePusher{}
		rec := serve(postGoalCreateHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), http.MethodPost, "/", body)
		if rec.Code != http.StatusOK || len(relay.emits) != 1 || !relay.emits[0] || len(pusher.frames) != 1 {
			t.Fatalf("status %d emits %v pushed %d", rec.Code, relay.emits, len(pusher.frames))
		}
	})

	t.Run("append failure does not fail the command", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		relay, pusher := &fakeGoalRelay{store: store, appendErr: errors.New("append goal event: boom")}, &fakePusher{}
		rec := serve(postGoalCreateHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), http.MethodPost, "/", body)
		got := decodeJSON[bitsgoals.CreateResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusCreated || got.Goal == nil || got.Goal.ID != 7 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(pusher.frames) != 0 {
			t.Fatalf("pushed %d frames after a failed append", len(pusher.frames))
		}
	})

	t.Run("wedged overlay does not fail the command", func(t *testing.T) {
		t.Parallel()
		// A real registry whose overlay outbox is full: Push drops the
		// connection (it replays from the log on reconnect) and never blocks.
		registry := overlayrelay.NewRegistry()
		dropped := make(chan struct{})
		registry.Add(7, 1, func() { close(dropped) })
		for i := 0; i < 64; i++ {
			registry.Push(7, overlayrelay.ServerFrame{Type: overlayrelay.MsgPong})
		}
		store := &fakeGoalStore{}
		h := postGoalCreateHandler(overlayrelay.NewGoalManager(store, &fakeGoalRelay{store: store}, registry, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger())
		rec := serve(h, http.MethodPost, "/", body)
		if rec.Code != http.StatusOK || decodeJSON[bitsgoals.CreateResponse](t, rec).Status != bitsgoals.CreateStatusCreated {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		select {
		case <-dropped:
		default:
			t.Fatal("wedged overlay was not dropped")
		}
	})

	t.Run("already active but gone or unreadable", func(t *testing.T) {
		t.Parallel()
		for name, store := range map[string]*fakeGoalStore{
			"gone":       {createErr: bitsgoals.ErrActiveGoalExists},
			"read error": {createErr: bitsgoals.ErrActiveGoalExists, activeErr: errors.New("pq: secret detail")},
		} {
			h, _, pusher := goalCreate(store)
			rec := serve(h, http.MethodPost, "/", body)
			got := decodeJSON[bitsgoals.CreateResponse](t, rec)
			if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusExists || got.Goal != nil || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body)
			}
			if len(pusher.frames) != 0 {
				t.Fatalf("%s: pushed %d frames", name, len(pusher.frames))
			}
		}
	})

	t.Run("bad input is 400 and never reaches the store", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		h, relay, pusher := goalCreate(store)
		for _, b := range []string{
			`not json`,
			`{"channel_twitch_id":"","target":500,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":0,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":1000000001,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"two words","title":"T"}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"chaos","title":" "}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"chaos","title":"` + strings.Repeat("a", bitsgoals.MaxTitleLen+1) + `"}`,
		} {
			if rec := serve(h, http.MethodPost, "/", b); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d body %s", b, rec.Code, rec.Body)
			}
		}
		if len(store.created) != 0 || len(relay.emits) != 0 || len(pusher.frames) != 0 {
			t.Fatalf("store called for bad input: %+v (relay %v, pushed %d)", store.created, relay.emits, len(pusher.frames))
		}
	})

	t.Run("store errors push nothing", func(t *testing.T) {
		t.Parallel()
		h, _, pusher := goalCreate(&fakeGoalStore{createErr: fmt.Errorf("x: %w", bitsgoals.ErrInvalid)})
		rec := serve(h, http.MethodPost, "/", body)
		if rec.Code != http.StatusBadRequest || len(pusher.frames) != 0 {
			t.Fatalf("store ErrInvalid: status %d, pushed %d", rec.Code, len(pusher.frames))
		}
		h, _, pusher = goalCreate(&fakeGoalStore{createErr: errors.New("pq: secret detail")})
		rec = serve(h, http.MethodPost, "/", body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") || len(pusher.frames) != 0 {
			t.Fatalf("store error: status %d body %s, pushed %d", rec.Code, rec.Body, len(pusher.frames))
		}
	})
}

func TestGoalCancelHandler(t *testing.T) {
	t.Parallel()
	active := bitsgoals.Goal{ID: 3, Title: "Old", Target: 500, Current: 250, Status: bitsgoals.StatusActive}

	const cancelBody = `{"channel_twitch_id":"9"}`

	t.Run("cancelled frame pushed", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{active: active}
		h, relay, pusher := goalCancel(store)
		rec := serve(h, http.MethodPost, "/", cancelBody)
		got := decodeJSON[bitsgoals.CancelResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CancelStatusDone || got.Goal == nil || got.Goal.Status != bitsgoals.StatusCancelled {
			t.Fatalf("cancel: status %d body %s", rec.Code, rec.Body)
		}
		if len(store.cancelled) != 1 || store.cancelled[0] != "9" || len(relay.emits) != 1 || !relay.emits[0] {
			t.Fatalf("cancelled = %v, emits = %v", store.cancelled, relay.emits)
		}
		ev, p := goalFrame(t, pusher)
		if ev.TwitchMessageId != "goal:3:cancelled" {
			t.Fatalf("event id = %q", ev.TwitchMessageId)
		}
		if p != (overlayrelay.GoalPayload{ID: 3, Title: "Old", Current: 250, Target: 500, Status: bitsgoals.StatusCancelled}) {
			t.Fatalf("payload = %+v", p)
		}
	})

	t.Run("no active goal pushes nothing", func(t *testing.T) {
		t.Parallel()
		h, _, pusher := goalCancel(&fakeGoalStore{cancelErr: fmt.Errorf("c: %w", bitsgoals.ErrNoActiveGoal)})
		rec := serve(h, http.MethodPost, "/", cancelBody)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"none","goal":null}` {
			t.Fatalf("none: status %d body %s", rec.Code, rec.Body)
		}
		if len(pusher.frames) != 0 {
			t.Fatalf("pushed %d frames for a no-op cancel", len(pusher.frames))
		}
	})

	t.Run("no active overlay device pushes nothing", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{active: active}
		relay, pusher := &fakeGoalRelay{store: store, noDevice: true}, &fakePusher{}
		rec := serve(postGoalCancelHandler(overlayrelay.NewGoalManager(relay.store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), http.MethodPost, "/", cancelBody)
		if rec.Code != http.StatusOK || decodeJSON[bitsgoals.CancelResponse](t, rec).Status != bitsgoals.CancelStatusDone {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(relay.emits) != 1 || relay.emits[0] || len(pusher.frames) != 0 {
			t.Fatalf("emits = %v, pushed %d", relay.emits, len(pusher.frames))
		}
	})

	t.Run("append failure does not fail the command", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{active: active}
		relay, pusher := &fakeGoalRelay{store: store, appendErr: errors.New("append goal event: boom")}, &fakePusher{}
		rec := serve(postGoalCancelHandler(overlayrelay.NewGoalManager(relay.store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), http.MethodPost, "/", cancelBody)
		got := decodeJSON[bitsgoals.CancelResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CancelStatusDone || got.Goal == nil || got.Goal.ID != 3 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(pusher.frames) != 0 {
			t.Fatalf("pushed %d frames after a failed append", len(pusher.frames))
		}
	})

	t.Run("bad input", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		h, relay, pusher := goalCancel(store)
		for _, b := range []string{`nope`, `{}`, `{"channel_twitch_id":"` + strings.Repeat("9", bitsgoals.MaxIDLen+1) + `"}`} {
			if rec := serve(h, http.MethodPost, "/", b); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d", b, rec.Code)
			}
		}
		if len(store.cancelled) != 0 || len(relay.emits) != 0 || len(pusher.frames) != 0 {
			t.Fatalf("bad input reached the store/relay: %v %v %d", store.cancelled, relay.emits, len(pusher.frames))
		}
	})

	t.Run("store error", func(t *testing.T) {
		t.Parallel()
		h, _, pusher := goalCancel(&fakeGoalStore{cancelErr: errors.New("pq: secret detail")})
		rec := serve(h, http.MethodPost, "/", cancelBody)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") || len(pusher.frames) != 0 {
			t.Fatalf("error: status %d body %s, pushed %d", rec.Code, rec.Body, len(pusher.frames))
		}
	})
}

// TestGoalEndpointsRequireBotHMAC drives the real api.CoreAPIClient through
// the HMAC middleware for all three routes: signed calls work, unsigned ones
// are refused and never reach the store. Not parallel: it sets an env var.
func TestGoalEndpointsRequireBotHMAC(t *testing.T) {
	const envKey = "GOAL_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	t.Setenv(envKey, keyHex)

	active := bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 250, Status: bitsgoals.StatusActive}
	store := &fakeGoalStore{display: active, displayFound: true, active: active,
		top: []bitsgoals.Contributor{{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 5, Anonymous: true}}}
	hmac := nivekmiddleware.NewHMACMiddleware(envKey)
	e := echo.New()
	g := e.Group("/api")
	g.GET(apilib.GetBotGoal, getGoalStatusHandler(statusManager(store), time.Now, quietLogger()), hmac)
	createH, _, _ := goalCreate(store)
	cancelH, _, _ := goalCancel(store)
	g.POST(apilib.PostBotGoalCreate, createH, hmac)
	g.POST(apilib.PostBotGoalCancel, cancelH, hmac)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	client, err := apilib.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := client.GoalStatus(ctx, "9")
	if err != nil || st.Goal == nil || st.Goal.ID != 9 || len(st.Top) != 1 || st.Top[0].DisplayName() != bitsgoals.AnonymousDisplayName {
		t.Fatalf("signed status = %+v, %v", st, err)
	}
	cr, err := client.GoalCreate(ctx, bitsgoals.CreateRequest{ChannelTwitchID: "9", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"})
	if err != nil || cr.Status != bitsgoals.CreateStatusCreated || cr.Goal == nil || cr.Goal.Title != "Chaos Mode" {
		t.Fatalf("signed create = %+v, %v", cr, err)
	}
	cc, err := client.GoalCancel(ctx, "9")
	if err != nil || cc.Status != bitsgoals.CancelStatusDone {
		t.Fatalf("signed cancel = %+v, %v", cc, err)
	}

	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, apilib.GetBotGoal + "?channel_twitch_id=9", ""},
		{http.MethodPost, apilib.PostBotGoalCreate, `{"channel_twitch_id":"9","target":5,"effect_key":"x","title":"y"}`},
		{http.MethodPost, apilib.PostBotGoalCancel, `{"channel_twitch_id":"9"}`},
	} {
		req, _ := http.NewRequest(r.method, srv.URL+"/api"+r.path, strings.NewReader(r.body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Fatalf("unsigned %s %s: status %d, want refused", r.method, r.path, resp.StatusCode)
		}
	}
	if len(store.created) != 1 || len(store.cancelled) != 1 {
		t.Fatalf("store calls: created %d cancelled %d, want 1 each (signed only)", len(store.created), len(store.cancelled))
	}
}

// TestGoalRoutesRegisteredWithBotAuth guards register.go: every !goal route
// must be bound with botAuth, never public.
func TestGoalRoutesRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		`e\.GET\(apilib\.GetBotGoal,`,
		`e\.POST\(apilib\.PostBotGoalCreate,`,
		`e\.POST\(apilib\.PostBotGoalCancel,`,
	} {
		re := regexp.MustCompile(`(?m)^\s*` + route + `.*, botAuth\)\s*$`)
		if !re.Match(src) {
			t.Errorf("register.go must register %s with botAuth", route)
		}
	}
}
