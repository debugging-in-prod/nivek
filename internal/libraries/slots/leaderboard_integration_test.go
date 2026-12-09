//go:build integration

package slots

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestIntegrationTopBalances checks the !top query against Postgres: zero
// balances excluded, highest first, ties ordered by updated_at then chatter
// id, LIMIT applied, and other channels never mixed in.
func TestIntegrationTopBalances(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 2)
	ctx := context.Background()

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []struct {
		ch, id, login string
		bal           int64
		at            time.Duration
	}{
		{ch[0], "u1", "alice", 540, 0},
		{ch[0], "u2", "bob", 300, 2 * time.Minute},
		{ch[0], "u3", "carol", 300, time.Minute}, // ties bob, changed less recently
		{ch[0], "u5", "erin", 120, time.Minute},
		{ch[0], "u4", "dave", 120, time.Minute}, // same balance and time as erin: id decides
		{ch[0], "u6", "frank", 50, 0},
		{ch[0], "u7", "zero", 0, 0},
		{ch[1], "u9", "other", 9999, 0},
	}
	for _, r := range rows {
		if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_balance
			(channel_twitch_id, chatter_twitch_id, chatter_login, balance, updated_at) VALUES ($1, $2, $3, $4, $5)`,
			r.ch, r.id, r.login, r.bal, base.Add(r.at)); err != nil {
			t.Fatal(err)
		}
	}

	store := NewStore(sess)
	got, err := store.TopBalances(ctx, ch[0], LeaderboardSize)
	if err != nil {
		t.Fatal(err)
	}
	want := []LeaderboardEntry{{"alice", 540}, {"carol", 300}, {"bob", 300}, {"dave", 120}, {"erin", 120}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("top = %v, want %v", got, want)
	}

	// Zero balances never appear, even when there is room.
	all, err := store.TopBalances(ctx, ch[0], 100)
	if err != nil || len(all) != 6 {
		t.Fatalf("all = %v, %v (want the 6 non-zero rows)", all, err)
	}

	// An empty channel is an empty, non-nil list through the service.
	svc := newService(store, CryptoRoller{}, time.Now, NewSpinID)
	empty, err := svc.Leaderboard(ctx, "it_slots_no_such_channel")
	if err != nil || empty.Entries == nil || len(empty.Entries) != 0 || empty.UnitName != DefaultUnitName {
		t.Fatalf("empty = %+v, %v", empty, err)
	}
}
