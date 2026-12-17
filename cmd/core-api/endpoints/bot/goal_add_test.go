package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

func goalAdd(store *fakeGoalStore) (echo.HandlerFunc, *fakeGoalRelay, *fakePusher) {
	relay, pusher := &fakeGoalRelay{store: store}, &fakePusher{}
	return postGoalAddHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger()), relay, pusher
}

func addBody(bits int64, messageID string) string {
	b, _ := json.Marshal(bitsgoals.AddRequest{ChannelTwitchID: "9", Bits: bits, MessageID: messageID})
	return string(b)
}

func TestGoalAddHandlerAddsAndPushesGoalFrame(t *testing.T) {
	t.Parallel()
	store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 250, Status: bitsgoals.StatusActive}, activeFound: true}
	h, relay, pusher := goalAdd(store)

	rec := serve(h, http.MethodPost, "/", addBody(100, "msg-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	got := decodeJSON[bitsgoals.AddResponse](t, rec)
	if got.Status != bitsgoals.AddStatusAdded || got.Unlocked || got.Goal == nil || got.Goal.Current != 350 {
		t.Fatalf("body = %+v", got)
	}
	ev, p := goalFrame(t, pusher)
	if ev.TwitchMessageId != "goal:9:350" || p.Current != 350 || p.Status != bitsgoals.StatusActive {
		t.Fatalf("frame = %+v payload %+v", ev, p)
	}
	if len(relay.adds) != 1 || relay.adds[0] != (bitsgoals.AddRequest{ChannelTwitchID: "9", Bits: 100, MessageID: "msg-1"}) {
		t.Fatalf("adds = %+v", relay.adds)
	}
	if len(relay.emits) != 1 || !relay.emits[0] {
		t.Fatalf("emits = %v", relay.emits)
	}
}

func TestGoalAddHandlerUnlockPushesGoalThenUnlockedOnce(t *testing.T) {
	t.Parallel()
	store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 450, Status: bitsgoals.StatusActive}, activeFound: true}
	h, _, pusher := goalAdd(store)

	got := decodeJSON[bitsgoals.AddResponse](t, serve(h, http.MethodPost, "/", addBody(100, "msg-1")))
	if got.Status != bitsgoals.AddStatusAdded || !got.Unlocked || got.Goal == nil || got.Goal.Status != bitsgoals.StatusUnlocked {
		t.Fatalf("body = %+v", got)
	}
	if len(pusher.frames) != 2 || pusher.frames[0].Event.Kind != overlayrelay.KindGoal ||
		pusher.frames[1].Event.Kind != overlayrelay.KindGoalUnlocked || pusher.frames[1].Event.TwitchMessageId != "goal_unlocked:9" {
		t.Fatalf("frames = %+v", pusher.frames)
	}

	// The goal is no longer active: a later add pushes nothing more.
	got = decodeJSON[bitsgoals.AddResponse](t, serve(h, http.MethodPost, "/", addBody(5, "msg-2")))
	if got.Status != bitsgoals.AddStatusNone || got.Goal != nil {
		t.Fatalf("after unlock = %+v", got)
	}
	if len(pusher.frames) != 2 {
		t.Fatalf("frames after unlock = %d", len(pusher.frames))
	}

	// A redelivery of the unlocking message is "duplicate" (the bot stays
	// silent), not "none", and pushes nothing.
	got = decodeJSON[bitsgoals.AddResponse](t, serve(h, http.MethodPost, "/", addBody(100, "msg-1")))
	if got.Status != bitsgoals.AddStatusDuplicate || got.Unlocked || got.Goal == nil || got.Goal.Status != bitsgoals.StatusUnlocked {
		t.Fatalf("redelivery after unlock = %+v", got)
	}
	if len(pusher.frames) != 2 {
		t.Fatalf("frames after redelivery = %d", len(pusher.frames))
	}
}

func TestGoalAddHandlerNoneDuplicateAndNoDevice(t *testing.T) {
	t.Parallel()
	t.Run("no active goal", func(t *testing.T) {
		t.Parallel()
		h, _, pusher := goalAdd(&fakeGoalStore{})
		rec := serve(h, http.MethodPost, "/", addBody(100, "msg-1"))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"none","goal":null,"unlocked":false}` {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(pusher.frames) != 0 {
			t.Fatal("pushed a frame with no active goal")
		}
	})
	t.Run("redelivered message counts once", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Target: 500, Status: bitsgoals.StatusActive}, activeFound: true}
		h, _, pusher := goalAdd(store)
		_ = serve(h, http.MethodPost, "/", addBody(100, "msg-1"))
		got := decodeJSON[bitsgoals.AddResponse](t, serve(h, http.MethodPost, "/", addBody(100, "msg-1")))
		if got.Status != bitsgoals.AddStatusDuplicate || got.Goal == nil || got.Goal.Current != 100 {
			t.Fatalf("replay = %+v", got)
		}
		if len(pusher.frames) != 1 {
			t.Fatalf("frames = %d, want 1", len(pusher.frames))
		}
	})
	t.Run("no overlay device: counted, nothing pushed", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Target: 500, Status: bitsgoals.StatusActive}, activeFound: true}
		h, relay, pusher := goalAdd(store)
		relay.noDevice = true
		got := decodeJSON[bitsgoals.AddResponse](t, serve(h, http.MethodPost, "/", addBody(100, "msg-1")))
		if got.Status != bitsgoals.AddStatusAdded || len(pusher.frames) != 0 || relay.emits[0] {
			t.Fatalf("body %+v frames %d emits %v", got, len(pusher.frames), relay.emits)
		}
	})
}

func TestGoalAddHandlerRejectsBadInput(t *testing.T) {
	t.Parallel()
	store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Target: 500, Status: bitsgoals.StatusActive}, activeFound: true}
	h, relay, _ := goalAdd(store)
	for name, body := range map[string]string{
		"not json":     "{",
		"zero":         addBody(0, "m"),
		"negative":     addBody(-5, "m"),
		"over the cap": addBody(bitsgoals.MaxManualAdd+1, "m"),
		"no message":   addBody(5, ""),
		"no channel":   `{"bits":5,"message_id":"m"}`,
	} {
		if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body)
		}
	}
	if len(relay.adds) != 0 {
		t.Fatalf("bad input reached the relay: %+v", relay.adds)
	}
}

func TestGoalAddHandlerErrorIs500WithoutDetail(t *testing.T) {
	t.Parallel()
	store := &fakeGoalStore{active: bitsgoals.Goal{ID: 9, Target: 500, Status: bitsgoals.StatusActive}, activeFound: true}
	relay, pusher := &errAddRelay{fakeGoalRelay{store: store}}, &fakePusher{}
	h := postGoalAddHandler(overlayrelay.NewGoalManager(store, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), quietLogger())
	rec := serve(h, http.MethodPost, "/", addBody(5, "m"))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

// errAddRelay fails every AddToGoal with an internal error.
type errAddRelay struct{ fakeGoalRelay }

func (r *errAddRelay) AddToGoal(_ context.Context, _ bitsgoals.AddRequest, _ bool, _ func(error)) (overlayrelay.GoalAddResult, error) {
	return overlayrelay.GoalAddResult{}, errors.New("pq: secret detail")
}
