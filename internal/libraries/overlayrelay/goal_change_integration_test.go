//go:build integration

// Runs !goal create/cancel through the relay's transactional ChangeGoal
// against a real Postgres (the CI "db-migrations" job). Uses goalFixture from
// goal_integration_test.go.
//
//	go test -tags integration ./internal/libraries/overlayrelay/ -run Integration
package overlayrelay

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

func createChange(channelTwitchID, title string, target int64) GoalChange {
	return func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
		return goals.CreateGoal(ctx, channelTwitchID, title, target, "confetti")
	}
}

func cancelChange(channelTwitchID string) GoalChange {
	return func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
		return goals.Cancel(ctx, channelTwitchID)
	}
}

// create and cancel run a !goal create / cancel for the fixture's channel.
func (f *goalFixture) create(emit bool, title string, target int64) (GoalChangeResult, error) {
	return f.svc.ChangeGoal(context.Background(), f.twitchID, emit, createChange(f.twitchID, title, target))
}

func (f *goalFixture) cancel(emit bool) (GoalChangeResult, error) {
	return f.svc.ChangeGoal(context.Background(), f.twitchID, emit, cancelChange(f.twitchID))
}

// TestIntegrationGoalChangeCreateAndCancelAppend: a create appends a stored,
// sequenced "goal" event with status active, a cancel one with status
// cancelled, both replayable from the log; afterwards the after-ready state
// lookup does not resend the cancelled goal.
func TestIntegrationGoalChangeCreateAndCancelAppend(t *testing.T) {
	f := newGoalFixture(t)

	res, err := f.create(true, "Confetti", 500)
	if err != nil || !res.Appended || res.EmitErr != nil {
		t.Fatalf("create: res = %+v, err = %v", res, err)
	}
	g := res.Goal
	if g.Status != bitsgoals.StatusActive || f.goal(g.ID).Status != bitsgoals.StatusActive {
		t.Fatalf("create: goal = %+v", g)
	}
	created := res.Event
	if created.Kind != KindGoal || created.Seq <= 0 || created.UserId != f.userID ||
		created.TwitchMessageId != fmt.Sprintf("goal:%d:active", g.ID) {
		t.Fatalf("create event = %+v", created)
	}
	if p := goalPayloadOf(t, created); p != (GoalPayload{ID: g.ID, Title: "Confetti", Current: 0, Target: 500, Status: "active", EffectKey: "confetti"}) {
		t.Fatalf("create payload = %+v", p)
	}

	// B2 progress frames go on as before, after the create frame.
	f.ingest(f.incoming(KindCheer, "c1", 120), true)

	res, err = f.cancel(true)
	if err != nil || !res.Appended || res.EmitErr != nil {
		t.Fatalf("cancel: res = %+v, err = %v", res, err)
	}
	cancelled := res.Event
	if cancelled.TwitchMessageId != fmt.Sprintf("goal:%d:cancelled", g.ID) || cancelled.Kind != KindGoal {
		t.Fatalf("cancel event = %+v", cancelled)
	}
	if p := goalPayloadOf(t, cancelled); p != (GoalPayload{ID: g.ID, Title: "Confetti", Current: 120, Target: 500, Status: "cancelled", EffectKey: "confetti"}) {
		t.Fatalf("cancel payload = %+v", p)
	}

	// A reconnecting overlay replays: create, cheer, goal progress, cancel.
	log := f.log()
	var kinds, ids []string
	for _, e := range log {
		kinds = append(kinds, string(e.Kind))
		ids = append(ids, e.TwitchMessageId)
	}
	if len(log) != 4 || log[0].Seq != created.Seq || log[3].Seq != cancelled.Seq ||
		fmt.Sprint(kinds) != "[goal cheer goal goal]" ||
		ids[2] != fmt.Sprintf("goal:%d:120", g.ID) {
		t.Fatalf("log = %v %v", kinds, ids)
	}
	for i := 1; i < len(log); i++ {
		if log[i].Seq != log[i-1].Seq+1 {
			t.Fatalf("log seqs not consecutive: %+v", log)
		}
	}

	// After ready: a cancelled goal is never resent (as active or at all).
	if got, found, err := f.svc.CurrentGoal(f.userID, time.Now()); err != nil || found {
		t.Fatalf("state after cancel: %+v found=%v err=%v", got, found, err)
	}
}

// TestIntegrationGoalChangeNoOpsAppendNothing: "already active" and "no
// active goal" return their errors, change nothing and append nothing.
func TestIntegrationGoalChangeNoOpsAppendNothing(t *testing.T) {
	f := newGoalFixture(t)

	if _, err := f.cancel(true); !errors.Is(err, bitsgoals.ErrNoActiveGoal) {
		t.Fatalf("cancel with none: err = %v", err)
	}
	if n := len(f.log()); n != 0 {
		t.Fatalf("cancel with none appended %d events", n)
	}

	res, err := f.create(true, "First", 500)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.log())
	if _, err := f.create(true, "Second", 900); !errors.Is(err, bitsgoals.ErrActiveGoalExists) {
		t.Fatalf("second create: err = %v", err)
	}
	if n := len(f.log()); n != before {
		t.Fatalf("second create appended: log %d -> %d", before, n)
	}
	if active, found, err := f.goals.GetActive(context.Background(), f.twitchID); err != nil || !found || active.ID != res.Goal.ID || active.Title != "First" {
		t.Fatalf("active after conflict = %+v %v %v", active, found, err)
	}

	// Invalid input is rejected before any write.
	if _, err := f.create(true, " ", 500); !errors.Is(err, bitsgoals.ErrInvalid) {
		t.Fatalf("invalid create: err = %v", err)
	}
	if n := len(f.log()); n != before {
		t.Fatalf("invalid create appended: log %d -> %d", before, n)
	}
}

// TestIntegrationGoalChangeNoDeviceAppendsNothing: emit=false still commits
// the change but writes nothing to the relay log.
func TestIntegrationGoalChangeNoDeviceAppendsNothing(t *testing.T) {
	f := newGoalFixture(t)

	res, err := f.create(false, "Quiet", 500)
	if err != nil || res.Appended || res.EmitErr != nil || f.goal(res.Goal.ID).Status != bitsgoals.StatusActive {
		t.Fatalf("create: res = %+v, err = %v", res, err)
	}
	res, err = f.cancel(false)
	if err != nil || res.Appended || f.goal(res.Goal.ID).Status != bitsgoals.StatusCancelled {
		t.Fatalf("cancel: res = %+v, err = %v", res, err)
	}
	if n := len(f.log()); n != 0 {
		t.Fatalf("log = %d events, want 0", n)
	}
}

// TestIntegrationGoalChangeAppendFailureKeepsChange: an append that fails
// with an aborting SQL error, or panics, is rolled back to its savepoint and
// reported in EmitErr; the create/cancel itself commits.
func TestIntegrationGoalChangeAppendFailureKeepsChange(t *testing.T) {
	f := newGoalFixture(t)

	for _, panics := range []bool{false, true} {
		old := goalChangeEffect
		goalChangeEffect = func(g bitsgoals.Goal) Effect {
			real := old(g)
			return func(tx EffectTx, ev Event) error {
				// The real append first, so the rollback has something to undo.
				if err := real(tx, ev); err != nil {
					return err
				}
				if panics {
					panic("append bug")
				}
				_, err := tx.Session().SQL().ExecContext(tx.Context(), `SELECT 1 FROM nivek.overlay_event_no_such_table`)
				return err
			}
		}
		created, cerr := f.create(true, "Confetti", 500)
		cancelled, xerr := f.cancel(true)
		goalChangeEffect = old

		if cerr != nil || created.Appended || created.EmitErr == nil {
			t.Fatalf("panic=%v: create = %+v, err = %v", panics, created, cerr)
		}
		if xerr != nil || cancelled.Appended || cancelled.EmitErr == nil {
			t.Fatalf("panic=%v: cancel = %+v, err = %v", panics, cancelled, xerr)
		}
		if g := f.goal(created.Goal.ID); g.Status != bitsgoals.StatusCancelled {
			t.Fatalf("panic=%v: goal changes not committed: %+v", panics, g)
		}
		if n := len(f.log()); n != 0 {
			t.Fatalf("panic=%v: log = %d events, want 0 (append rolled back)", panics, n)
		}
	}

	// Healthy again: the next create appends.
	if res, err := f.create(true, "Confetti", 500); err != nil || !res.Appended {
		t.Fatalf("after failures: res = %+v, err = %v", res, err)
	}
}

// TestIntegrationGoalChangeUnknownBroadcaster: a channel with no local user
// still gets its goal change; the missing broadcaster is reported in EmitErr.
func TestIntegrationGoalChangeUnknownBroadcaster(t *testing.T) {
	f := newGoalFixture(t)
	ghost := "97" + f.tag
	t.Cleanup(func() {
		_, _ = f.sess.SQL().ExecContext(context.Background(), `DELETE FROM nivek.bits_goal WHERE channel_twitch_id = $1`, ghost)
	})

	res, err := f.svc.ChangeGoal(context.Background(), ghost, true, createChange(ghost, "Ghost", 500))
	if err != nil || res.Appended || !errors.Is(res.EmitErr, ErrUnknownBroadcaster) || res.Goal.ID == 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

// TestIntegrationGoalStateAfterCancelSkipsCancelled: with a goal unlocked
// within GoalStateUnlockedWindow, a later goal that is created and cancelled
// does not hide it: the after-ready frame shows the unlocked goal, never the
// cancelled one.
func TestIntegrationGoalStateAfterCancelSkipsCancelled(t *testing.T) {
	f := newGoalFixture(t)

	first := f.createGoal(100)
	f.ingest(f.incoming(KindCheer, "unlock", 100), true)

	res, err := f.create(true, "Second", 500)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cancel(true); err != nil {
		t.Fatal(err)
	}
	got, found, err := f.svc.CurrentGoal(f.userID, time.Now())
	if err != nil || !found || got.ID != first.ID || got.Status != bitsgoals.StatusUnlocked || got.ID == res.Goal.ID {
		t.Fatalf("state = %+v found=%v err=%v", got, found, err)
	}
}
