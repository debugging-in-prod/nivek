//go:build integration

// Runs the broadcaster's manual "!goal add" (AddToGoal) against a real
// Postgres, next to real Bits through IngestWith + GoalEffect: the CI
// "db-migrations" job.
//
//	go test -tags integration ./internal/libraries/overlayrelay/ -run Integration
package overlayrelay

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

func (f *goalFixture) manualAdd(bits int64, id string, emit bool) (GoalAddResult, error) {
	f.t.Helper()
	return f.svc.AddToGoal(context.Background(), bitsgoals.AddRequest{
		ChannelTwitchID: f.twitchID, Bits: bits, MessageID: id + "-" + f.tag,
	}, emit, nil)
}

// TestIntegrationManualAddCountsAndEmitsLikeBits: a manual add appends the
// same "goal" event real Bits do, is stored as a marked contribution, and a
// redelivered message counts once.
func TestIntegrationManualAddCountsAndEmitsLikeBits(t *testing.T) {
	f := newGoalFixture(t)
	g := f.createGoal(1000)

	f.ingest(f.incoming(KindCheer, "real-1", 100), true)
	res, err := f.manualAdd(250, "m1", true)
	if err != nil || !res.Result.Counted || res.Result.JustUnlocked || res.EmitErr != nil {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if len(res.Events) != 1 || res.Events[0].Kind != KindGoal || res.Events[0].TwitchMessageId != fmt.Sprintf("goal:%d:350", g.ID) {
		t.Fatalf("events = %+v", res.Events)
	}
	if p := goalPayloadOf(t, res.Events[0]); p != (GoalPayload{ID: g.ID, Title: "Confetti", Current: 350, Target: 1000, Status: "active", EffectKey: "confetti"}) {
		t.Fatalf("payload = %+v", p)
	}
	// Stored in the relay log (replayable), right after the cheer's frames.
	log := f.log()
	if last := log[len(log)-1]; last.Seq != res.Events[0].Seq || last.Kind != KindGoal {
		t.Fatalf("log tail = %+v", last)
	}
	if src := f.contributions(g.ID)["manual:m1-"+f.tag]; src != bitsgoals.ManualSource {
		t.Fatalf("contributions = %v", f.contributions(g.ID))
	}

	again, err := f.manualAdd(250, "m1", true)
	if err != nil || again.Result.Counted || len(again.Events) != 0 || f.goal(g.ID).Current != 350 {
		t.Fatalf("replay = %+v, err = %v, current = %d", again, err, f.goal(g.ID).Current)
	}

	// Manual adds never appear as a top contributor.
	top, err := f.goals.TopContributors(context.Background(), g.ID, 5)
	if err != nil || len(top) != 1 || top[0].ChatterLogin != "alice" || top[0].Bits != 100 {
		t.Fatalf("top = %+v, err = %v", top, err)
	}
}

// TestIntegrationManualAddUnlocksOnce: the manual add that reaches the target
// appends goal then exactly one goal_unlocked, whose top contributor is the
// real cheerer; later manual adds and real Bits count and emit nothing.
func TestIntegrationManualAddUnlocksOnce(t *testing.T) {
	f := newGoalFixture(t)
	g := f.createGoal(500)

	f.ingest(f.incoming(KindCheer, "real-1", 100), true) // alice 100
	res, err := f.manualAdd(400, "m1", true)
	if err != nil || !res.Result.JustUnlocked {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if len(res.Events) != 2 || res.Events[0].Kind != KindGoal || res.Events[1].Kind != KindGoalUnlocked ||
		res.Events[1].Seq != res.Events[0].Seq+1 || res.Events[1].TwitchMessageId != fmt.Sprintf("goal_unlocked:%d", g.ID) {
		t.Fatalf("events = %+v", res.Events)
	}
	up := unlockedPayloadOf(t, res.Events[1])
	if up.Status != "unlocked" || up.Current != 500 || up.TopContributor == nil ||
		up.TopContributor.Name != "alice" || up.TopContributor.Bits != 100 {
		t.Fatalf("goal_unlocked = %+v (top %+v)", up, up.TopContributor)
	}

	if _, err := f.manualAdd(10, "m2", true); !errors.Is(err, bitsgoals.ErrNoActiveGoal) {
		t.Fatalf("add after unlock: err = %v", err)
	}
	if after := f.ingest(f.incoming(KindCheer, "real-2", 1000), true); len(after.FollowUps) != 0 || after.EffectErr != nil {
		t.Fatalf("cheer after unlock = %+v", after)
	}
	unlocks := 0
	for _, e := range f.log() {
		if e.Kind == KindGoalUnlocked {
			unlocks++
		}
	}
	if unlocks != 1 || f.goal(g.ID).Current != 500 {
		t.Fatalf("unlock events = %d, current = %d", unlocks, f.goal(g.ID).Current)
	}
}

// TestIntegrationManualAddOnlyHasNoTopContributor: a goal unlocked by test
// adds alone thanks nobody.
func TestIntegrationManualAddOnlyHasNoTopContributor(t *testing.T) {
	f := newGoalFixture(t)
	f.createGoal(100)
	if _, err := f.manualAdd(60, "m1", true); err != nil {
		t.Fatal(err)
	}
	res, err := f.manualAdd(60, "m2", true)
	if err != nil || len(res.Events) != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if up := unlockedPayloadOf(t, res.Events[1]); up.TopContributor != nil {
		t.Fatalf("top_contributor = %+v, want none", up.TopContributor)
	}
}

// TestIntegrationManualAddNoGoalOrNoDevice: no active goal writes nothing; no
// overlay device still counts but appends nothing.
func TestIntegrationManualAddNoGoalOrNoDevice(t *testing.T) {
	f := newGoalFixture(t)
	if _, err := f.manualAdd(10, "m0", true); !errors.Is(err, bitsgoals.ErrNoActiveGoal) {
		t.Fatalf("no goal: err = %v", err)
	}
	g := f.createGoal(100)
	before := len(f.log())
	res, err := f.manualAdd(10, "m1", false)
	if err != nil || !res.Result.Counted || len(res.Events) != 0 || len(f.log()) != before || f.goal(g.ID).Current != 10 {
		t.Fatalf("no device: res = %+v, err = %v", res, err)
	}
}
