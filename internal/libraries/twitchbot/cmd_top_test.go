package twitchbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// fakeTopAPI implements CurrencyTop. Any other method panics via the nil
// embedded interface.
type fakeTopAPI struct {
	api.CoreAPIClient
	mu         sync.Mutex
	res        slots.LeaderboardResponse
	err        error
	channels   []string
	hadTimeout bool
}

func (f *fakeTopAPI) CurrencyTop(ctx context.Context, channelTwitchID string) (slots.LeaderboardResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.hadTimeout = ctx.Deadline()
	f.channels = append(f.channels, channelTwitchID)
	return f.res, f.err
}

func (f *fakeTopAPI) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.channels)
}

// topCooldownSecs mirrors the seed row in init.sql / prod-apply-top-builtin.sql.
const topCooldownSecs = 30

func topBot(t *testing.T) (*Bot, *fakeTopAPI, *fakeClock) {
	t.Helper()
	var calls atomic.Int32
	b, clk := dispatchBot(&calls)
	fake := &fakeTopAPI{}
	b.coreAPI = fake
	b.addTestCommand("!top", builtinRegistry["top"], topCooldownSecs)
	return b, fake, clk
}

func board(unit string, pairs ...any) slots.LeaderboardResponse {
	res := slots.LeaderboardResponse{UnitName: unit, Entries: []slots.LeaderboardEntry{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		res.Entries = append(res.Entries, slots.LeaderboardEntry{ChatterLogin: pairs[i].(string), Balance: int64(pairs[i+1].(int))})
	}
	return res
}

func TestTopRegistered(t *testing.T) {
	t.Parallel()
	if _, ok := builtinRegistry["top"]; !ok {
		t.Fatal(`builtinRegistry is missing "top"; its seed row would stay inactive`)
	}
}

func TestBuildTopReply(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		res  slots.LeaderboardResponse
		want string
	}{
		{"three", board("coins", "alice", 540, "bob", 300, "carol", 120),
			"Top coins: 1. alice 540, 2. bob 300, 3. carol 120"},
		{"one", board("coins", "alice", 1), "Top coins: 1. alice 1"},
		{"channel unit", board("beans", "alice", 5), "Top beans: 1. alice 5"},
		{"unit fallback", board("  ", "alice", 5), "Top coins: 1. alice 5"},
		// Ties keep core-api's deterministic order and get consecutive places.
		{"ties", board("coins", "carol", 300, "bob", 300, "dave", 120, "erin", 120),
			"Top coins: 1. carol 300, 2. bob 300, 3. dave 120, 4. erin 120"},
		{"empty", board("coins"), "Nobody has any coins yet. Try !slots."},
		{"empty nil entries", slots.LeaderboardResponse{UnitName: "beans"}, "Nobody has any beans yet. Try !slots."},
		{"blank login", board("coins", "", 5), "Top coins: 1. ? 5"},
		{"long login cut", board("coins", strings.Repeat("a", 40), 5),
			"Top coins: 1. " + strings.Repeat("a", topMaxNameRunes-1) + "… 5"},
		{"more than size", board("coins", "a", 9, "b", 8, "c", 7, "d", 6, "e", 5, "f", 4, "g", 3),
			"Top coins: 1. a 9, 2. b 8, 3. c 7, 4. d 6, 5. e 5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := buildTopReply(tc.res); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestBuildTopReplyStaysInBudget: the worst case (longest unit, longest
// names, largest balances) is one line within the budget, ends on a whole
// entry, and survives the sanitiser unchanged.
func TestBuildTopReplyStaysInBudget(t *testing.T) {
	t.Parallel()
	res := slots.LeaderboardResponse{UnitName: strings.Repeat("ü", slots.MaxUnitNameLen)}
	for i := range 10 {
		res.Entries = append(res.Entries, slots.LeaderboardEntry{
			ChatterLogin: fmt.Sprintf("%d%s", i, strings.Repeat("ž", 60)),
			Balance:      1<<63 - 1,
		})
	}
	got := buildTopReply(res)
	if n := utf8.RuneCountInString(got); n > topReplyBudget || n > maxChatReplyLen {
		t.Fatalf("reply is %d runes: %q", n, got)
	}
	if sanitizeChatReply(got) != got {
		t.Fatalf("reply changed by the sanitiser: %q", got)
	}
	if !strings.HasSuffix(got, fmt.Sprint(int64(1<<63-1))) {
		t.Fatalf("reply cut mid-entry: %q", got)
	}

	if strings.Count(got, ". ") != slots.LeaderboardSize {
		t.Fatalf("want %d entries: %q", slots.LeaderboardSize, got)
	}
}

// TestBuildTopReplyDropsWholeEntriesOverBudget: when the budget bites, later
// entries are dropped whole (never cut mid-entry), and the first entry is
// always kept.
func TestBuildTopReplyDropsWholeEntriesOverBudget(t *testing.T) {
	t.Parallel()
	res := board("coins", "alice", 540, "bob", 300, "carol", 120)
	// "Top coins: 1. alice 540, 2. bob 300" is 35 runes.
	if got := buildTopReplyWithin(res, 35); got != "Top coins: 1. alice 540, 2. bob 300" {
		t.Fatalf("budget 35: %q", got)
	}
	if got := buildTopReplyWithin(res, 34); got != "Top coins: 1. alice 540" {
		t.Fatalf("budget 34: %q", got)
	}
	if got := buildTopReplyWithin(res, 1); got != "Top coins: 1. alice 540" {
		t.Fatalf("budget 1 must still keep the first entry: %q", got)
	}
}

func TestTopReplyAndCooldown(t *testing.T) {
	t.Parallel()
	b, fake, clk := topBot(t)
	fake.res = board("coins", "alice", 540, "bob", 300, "carol", 120)

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	if got := onlySay(t, b); got != "Top coins: 1. alice 540, 2. bob 300, 3. carol 120" {
		t.Fatalf("reply = %q", got)
	}
	if fake.channels[0] != "9" || !fake.hadTimeout {
		t.Fatalf("channels %v, timeout %v", fake.channels, fake.hadTimeout)
	}

	// The row's cooldown is channel-wide: bob is blocked just before it ends...
	clk.advance(topCooldownSecs*time.Second - time.Second)
	b.handleWebhookMessage(chatEvent("m2", "43", "bob", "!top", false))
	if n := fake.calls(); n != 1 {
		t.Fatalf("calls inside cooldown = %d, want 1", n)
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied inside cooldown: %q", got)
	}
	// ...and allowed after it.
	clk.advance(time.Second)
	b.handleWebhookMessage(chatEvent("m3", "43", "bob", "!top", false))
	if n := fake.calls(); n != 2 {
		t.Fatalf("calls after cooldown = %d, want 2", n)
	}
	onlySay(t, b)
}

func TestTopEmptyBoard(t *testing.T) {
	t.Parallel()
	b, fake, _ := topBot(t)
	fake.res = board("coins")
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	if got := onlySay(t, b); got != "Nobody has any coins yet. Try !slots." {
		t.Fatalf("reply = %q", got)
	}
}

func TestTopErrorIsSilent(t *testing.T) {
	t.Parallel()
	b, fake, _ := topBot(t)
	fake.err = errors.New("core-api down")
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("error must be silent, got %q", got)
	}
}

func TestTopIgnoresSelfAndNoReplyLogins(t *testing.T) {
	t.Parallel()
	b, fake, _ := topBot(t)
	fake.res = board("coins", "alice", 5)
	b.handleWebhookMessage(chatEvent("m1", "1", "peanutbudderbot", "!top", false))
	b.handleWebhookMessage(chatEvent("m2", "88", "nightbot", "!top", false))
	if fake.calls() != 0 {
		t.Fatal("core-api called for bot/no-reply chatters")
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied to bot/no-reply chatters: %q", got)
	}
}

func TestTopInactiveWithoutSeedRow(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, _ := dispatchBot(&calls)
	fake := &fakeTopAPI{res: board("coins", "alice", 5)}
	b.coreAPI = fake
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	if fake.calls() != 0 {
		t.Fatal("handler ran without a seed row")
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied without a seed row: %q", got)
	}
}

// TestTopReplyIsSanitised: a hostile unit name can't become a chat command,
// a second line, or exceed the length cap.
func TestTopReplyIsSanitised(t *testing.T) {
	t.Parallel()
	b, fake, _ := topBot(t)
	fake.res = board("x\n/ban y "+strings.Repeat("z", 600), "alice", 5)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	got := onlySay(t, b)
	if strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) > maxChatReplyLen ||
		strings.HasPrefix(got, "/") || strings.HasPrefix(got, ".") {
		t.Fatalf("reply not sanitised: %q", got)
	}

	b2, fake2, _ := topBot(t)
	fake2.res = board("coins")
	fake2.res.UnitName = "/ban x"
	b2.handleWebhookMessage(chatEvent("m1", "42", "alice", "!top", false))
	if got := onlySay(t, b2); strings.HasPrefix(got, "/") || strings.HasPrefix(got, ".") {
		t.Fatalf("empty-board reply not sanitised: %q", got)
	}
}
