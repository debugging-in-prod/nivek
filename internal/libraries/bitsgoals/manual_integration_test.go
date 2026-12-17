//go:build integration

// Manual adds ("!goal add") against a real Postgres: the CI "db-migrations"
// job.
//
//	go test -tags integration ./internal/libraries/bitsgoals/ -run Integration
package bitsgoals

import (
	"context"
	"errors"
	"testing"
)

// TestIntegrationManualAddNotATopContributor: manual adds satisfy the table's
// CHECKs, count toward current (rows still sum to it), unlock once, and never
// show up in TopContributors or TopContributor.
func TestIntegrationManualAddNotATopContributor(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	tag := "it_bitsgoal_manual_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)
	g, err := store.CreateGoal(ctx, ch, "Chaos Mode", 1000, "chaos")
	if err != nil {
		t.Fatal(err)
	}

	manual := func(bits int64, id string) (AddResult, error) {
		var res AddResult
		err := store.InTx(ctx, func(tx Tx) error {
			var err error
			res, err = AddManual(tx, AddRequest{ChannelTwitchID: ch, Bits: bits, MessageID: tag + id})
			return err
		})
		return res, err
	}

	if _, err := manual(500, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := store.InTx(ctx, func(tx Tx) error {
		_, err := CountBits(tx, ch, BitsEvent{Source: SourceCheer, EventID: tag + "c1", ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 100})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Replay of m1 counts nothing.
	if res, err := manual(500, "m1"); err != nil || res.Counted || res.Goal.Current != 600 {
		t.Fatalf("replay = %+v, %v", res, err)
	}

	top, err := store.TopContributors(ctx, g.ID, 5)
	if err != nil || len(top) != 1 || top[0].ChatterTwitchID != "u1" || top[0].Bits != 100 {
		t.Fatalf("top = %+v, %v (manual add must not be listed)", top, err)
	}
	if err := store.InTx(ctx, func(tx Tx) error {
		c, found, err := tx.TopContributor(g.ID)
		if err != nil || !found || c.ChatterTwitchID != "u1" {
			t.Errorf("TopContributor = %+v, %v, %v", c, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The add that reaches the target unlocks once; nothing counts after.
	res, err := manual(400, "m2")
	if err != nil || !res.Counted || !res.JustUnlocked || res.Goal.Status != StatusUnlocked || res.Goal.Current != 1000 {
		t.Fatalf("unlocking add = %+v, %v", res, err)
	}
	if _, err := manual(1, "m3"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("add after unlock: %v", err)
	}
	if rows, sum := contributionRows(t, sess, g.ID); rows != 3 || sum != 1000 {
		t.Fatalf("rows = %d sum = %d, want 3 rows summing to current 1000", rows, sum)
	}
}

// TestIntegrationManualAddReplayAfterGoalEnded: a redelivered manual add whose
// goal has since unlocked or been cancelled is a silent replay (Counted false,
// the goal it counted toward, no error), never ErrNoActiveGoal, and writes
// nothing, also when a newer goal is active. A message never counted still
// gets ErrNoActiveGoal, and another channel's counted key is not a replay.
func TestIntegrationManualAddReplayAfterGoalEnded(t *testing.T) {
	sess := integrationSession(t)
	chs := uniqueChannels(t, sess, 2)
	ch, other := chs[0], chs[1]
	tag := "it_bitsgoal_manual_replay_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)

	manual := func(channel string, bits int64, id string) (AddResult, error) {
		var res AddResult
		err := store.InTx(ctx, func(tx Tx) error {
			var err error
			res, err = AddManual(tx, AddRequest{ChannelTwitchID: channel, Bits: bits, MessageID: tag + id})
			return err
		})
		return res, err
	}

	// Unlocked by the add, then redelivered.
	unlocked, err := store.CreateGoal(ctx, ch, "Chaos Mode", 500, "chaos")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := manual(ch, 500, "u1"); err != nil || !res.JustUnlocked {
		t.Fatalf("unlocking add = %+v, %v", res, err)
	}
	res, err := manual(ch, 500, "u1")
	if err != nil || res.Counted || res.JustUnlocked || res.Goal.ID != unlocked.ID ||
		res.Goal.Status != StatusUnlocked || res.Goal.Current != 500 {
		t.Fatalf("replay after unlock = %+v, %v", res, err)
	}
	if _, err := manual(ch, 1, "never"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("new message, no goal: %v", err)
	}
	// Another channel's counted key is not this channel's replay.
	if _, err := manual(other, 500, "u1"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("other channel: %v", err)
	}

	// Counted, then the goal is cancelled, then redelivered.
	cancelled, err := store.CreateGoal(ctx, ch, "Confetti", 1000, "confetti")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := manual(ch, 100, "c1"); err != nil || !res.Counted {
		t.Fatalf("add = %+v, %v", res, err)
	}
	if _, err := store.Cancel(ctx, ch); err != nil {
		t.Fatal(err)
	}
	res, err = manual(ch, 100, "c1")
	if err != nil || res.Counted || res.Goal.ID != cancelled.ID ||
		res.Goal.Status != StatusCancelled || res.Goal.Current != 100 {
		t.Fatalf("replay after cancel = %+v, %v", res, err)
	}

	// With a newer goal active, both redeliveries still count nothing.
	fresh, err := store.CreateGoal(ctx, ch, "Fresh", 1000, "fresh")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u1", "c1"} {
		if res, err := manual(ch, 100, id); err != nil || res.Counted {
			t.Fatalf("replay %s with a new goal = %+v, %v", id, res, err)
		}
	}

	// One row per counted add; the replays wrote none.
	for _, c := range []struct {
		goalID int64
		rows   int
		sum    int64
	}{{unlocked.ID, 1, 500}, {cancelled.ID, 1, 100}, {fresh.ID, 0, 0}} {
		if rows, sum := contributionRows(t, sess, c.goalID); rows != c.rows || sum != c.sum {
			t.Fatalf("goal %d: rows = %d sum = %d, want %d / %d", c.goalID, rows, sum, c.rows, c.sum)
		}
	}
	if g, _, err := store.GetActive(ctx, ch); err != nil || g.ID != fresh.ID || g.Current != 0 {
		t.Fatalf("fresh goal = %+v, %v", g, err)
	}
}
