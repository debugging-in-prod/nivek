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
