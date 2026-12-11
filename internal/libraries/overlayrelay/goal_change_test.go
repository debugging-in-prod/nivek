package overlayrelay

import (
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

// TestGoalChangeMessageID: create/cancel ids are "goal:<id>:<status>", never
// equal to a B2 progress id ("goal:<id>:<current>") or an unlock id, and fit
// overlay_event.twitch_message_id (VARCHAR(64)) for any goal id.
func TestGoalChangeMessageID(t *testing.T) {
	active := bitsgoals.Goal{ID: 9, Status: bitsgoals.StatusActive}
	cancelled := bitsgoals.Goal{ID: 9, Status: bitsgoals.StatusCancelled, Current: 250}
	if got := GoalChangeMessageID(active); got != "goal:9:active" {
		t.Fatalf("active id = %q", got)
	}
	if got := GoalChangeMessageID(cancelled); got != "goal:9:cancelled" {
		t.Fatalf("cancelled id = %q", got)
	}
	for _, g := range []bitsgoals.Goal{active, cancelled} {
		if id := GoalChangeMessageID(g); id == GoalMessageID(g) || id == GoalUnlockedMessageID(g) {
			t.Fatalf("%s collides with a B2 id", id)
		}
	}
	huge := bitsgoals.Goal{ID: math.MaxInt64, Status: bitsgoals.StatusCancelled}
	if n := len(GoalChangeMessageID(huge)); n > 64 {
		t.Fatalf("id length %d > 64", n)
	}
}

// TestGoalChangeEffectAppendsFullState: the effect appends one KindGoal event
// with the goal's full state under GoalChangeMessageID.
func TestGoalChangeEffectAppendsFullState(t *testing.T) {
	g := bitsgoals.Goal{ID: 4, Title: "Chaos", Current: 120, Target: 500, Status: bitsgoals.StatusCancelled, EffectKey: "chaos"}
	tx := &fakeEffectTx{}
	if err := goalChangeEffect(g)(tx, Event{}); err != nil {
		t.Fatal(err)
	}
	if len(tx.appended) != 1 {
		t.Fatalf("appended = %+v", tx.appended)
	}
	a := tx.appended[0]
	if a.TwitchMessageId != "goal:4:cancelled" || a.Kind != KindGoal {
		t.Fatalf("append = %+v", a)
	}
	var p GoalPayload
	if err := json.Unmarshal(a.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p != (GoalPayload{ID: 4, Title: "Chaos", Current: 120, Target: 500, Status: "cancelled", EffectKey: "chaos"}) {
		t.Fatalf("payload = %+v", p)
	}

	tx.err = errors.New("boom")
	if err := goalChangeEffect(g)(tx, Event{}); err == nil {
		t.Fatal("append error not returned")
	}
}
