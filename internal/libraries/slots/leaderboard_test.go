package slots

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestLeaderboard(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.settings["c2"] = Settings{UnitName: "beans", SlotsBet: 10, SlotsOdds: 20, SlotsPayout: 200, SlotsEnabled: false}
	many := make([]LeaderboardEntry, 0, 8)
	for i := range 8 {
		many = append(many, LeaderboardEntry{ChatterLogin: fmt.Sprintf("u%d", i), Balance: int64(100 - i)})
	}
	store.top = map[string][]LeaderboardEntry{"c1": many, "c2": {{ChatterLogin: "bob", Balance: 7}}}
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	res, err := svc.Leaderboard(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if store.topLimit != LeaderboardSize || len(res.Entries) != LeaderboardSize || res.UnitName != DefaultUnitName {
		t.Fatalf("limit %d, result %+v", store.topLimit, res)
	}

	// The channel's own unit name; a disabled machine still has a board.
	res, err = svc.Leaderboard(ctx, "c2")
	if err != nil || res.UnitName != "beans" || len(res.Entries) != 1 {
		t.Fatalf("c2 = %+v, %v", res, err)
	}

	// Empty channel: a non-nil empty list (serialises as [], not null), and
	// reading the board never creates a balance or a ledger row.
	res, err = svc.Leaderboard(ctx, "empty")
	if err != nil || res.Entries == nil || len(res.Entries) != 0 {
		t.Fatalf("empty = %+v, %v", res, err)
	}
	if len(store.balances) != 0 || len(store.ledger) != 0 {
		t.Fatalf("leaderboard wrote state: balances %v ledger %v", store.balances, store.ledger)
	}

	store.topErr = errors.New("db down")
	if _, err := svc.Leaderboard(ctx, "c1"); err == nil {
		t.Fatal("store error not returned")
	}
}

func TestValidateChannelID(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "  ", strings.Repeat("9", MaxIDLen+1)} {
		if err := ValidateChannelID(bad); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("ValidateChannelID(%q) = %v, want ErrInvalidRequest", bad, err)
		}
	}
	if err := ValidateChannelID("9"); err != nil {
		t.Fatal(err)
	}
}
