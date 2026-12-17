package twitchbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// fakeSlotsAPI implements the slots methods of api.CoreAPIClient. Any other
// method panics via the nil embedded interface.
type fakeSlotsAPI struct {
	api.CoreAPIClient
	mu         sync.Mutex
	spin       slots.SpinResponse
	balance    slots.BalanceResponse
	refill     slots.RefillResponse
	err        error
	spinReqs   []slots.SpinRequest
	balReqs    []slots.BalanceRequest
	refillReqs []slots.RefillRequest
	hadTimeout bool
}

func (f *fakeSlotsAPI) SlotsRefill(ctx context.Context, req slots.RefillRequest) (slots.RefillResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.hadTimeout = ctx.Deadline()
	f.refillReqs = append(f.refillReqs, req)
	return f.refill, f.err
}

func (f *fakeSlotsAPI) refillCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refillReqs)
}

func (f *fakeSlotsAPI) SlotsSpin(ctx context.Context, req slots.SpinRequest) (slots.SpinResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.hadTimeout = ctx.Deadline()
	f.spinReqs = append(f.spinReqs, req)
	return f.spin, f.err
}

func (f *fakeSlotsAPI) CurrencyBalance(ctx context.Context, req slots.BalanceRequest) (slots.BalanceResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.hadTimeout = ctx.Deadline()
	f.balReqs = append(f.balReqs, req)
	return f.balance, f.err
}

func (f *fakeSlotsAPI) calls() (spins, balances int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.spinReqs), len(f.balReqs)
}

// slotsBot is dispatchBot with the !slots (cooldown 0 = defaults), !balance
// and !refill (cooldown 10) seed rows loaded and a fake core-api.
func slotsBot(t *testing.T) (*Bot, *fakeSlotsAPI, *fakeClock) {
	t.Helper()
	var calls atomic.Int32
	b, clk := dispatchBot(&calls)
	fake := &fakeSlotsAPI{}
	b.coreAPI = fake
	b.addTestCommand(slotsTrigger, builtinRegistry["slots"], 0)
	b.addTestCommand(balanceTrigger, builtinRegistry["balance"], 10)
	b.addTestCommand(refillTrigger, builtinRegistry["refill"], 10)
	return b, fake, clk
}

func insufficient(balance, bet int64) slots.SpinResponse {
	return slots.SpinResponse{Status: slots.StatusInsufficientFunds, Symbols: []string{}, Bet: bet,
		NewBalance: balance, UnitName: "coins", DefaultBet: 10, RefillAmount: 1000}
}

func winResponse() slots.SpinResponse {
	return slots.SpinResponse{Status: slots.StatusWin, Symbols: []string{"seven", "seven", "seven"},
		Bet: 10, Payout: 200, NewBalance: 290, UnitName: "coins", SpinID: "abc"}
}

func TestSlotsRegistered(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"slots", "balance", "refill"} {
		if _, ok := builtinRegistry[k]; !ok {
			t.Fatalf("builtinRegistry is missing %q; its seed row would stay inactive", k)
		}
	}
}

func TestSlotsWinPostsOneLine(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.spin = winResponse()

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	if got := onlySay(t, b); got != "@alice hit the jackpot! +200 coins (balance: 290)" {
		t.Fatalf("win reply = %q", got)
	}
	if len(fake.spinReqs) != 1 {
		t.Fatalf("spin calls = %d", len(fake.spinReqs))
	}
	want := slots.SpinRequest{ChannelTwitchID: "9", ChannelLogin: "somechannel", ChatterTwitchID: "42", ChatterLogin: "alice", ChatterDisplayName: "alice"}
	if fake.spinReqs[0] != want {
		t.Fatalf("spin request = %+v, want %+v", fake.spinReqs[0], want)
	}
	if !fake.hadTimeout {
		t.Fatal("spin call on the message path must carry a deadline")
	}
}

func TestSlotsSilentOutcomes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp slots.SpinResponse
		err  error
	}{
		// Insufficient funds is no longer silent: see TestSlotsCantSpinReplies.
		{"lose", slots.SpinResponse{Status: slots.StatusLose, Symbols: []string{"cherry", "lemon", "bell"}, Bet: 10, NewBalance: 90, UnitName: "coins", SpinID: "x"}, nil},
		{"lose custom bet", slots.SpinResponse{Status: slots.StatusLose, Symbols: []string{"cherry", "lemon", "bell"}, Bet: 50, NewBalance: 50, UnitName: "coins", SpinID: "x"}, nil},
		{"disabled", slots.SpinResponse{Status: slots.StatusDisabled, Bet: 10, UnitName: "coins"}, nil},
		{"api error", slots.SpinResponse{}, errors.New("core-api down")},
		{"unknown status", slots.SpinResponse{Status: "jackpot?"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := slotsBot(t)
			fake.spin, fake.err = tc.resp, tc.err
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
			if got := drainSays(b); len(got) != 0 {
				t.Fatalf("%s must be silent, got %q", tc.name, got)
			}
			if s, _ := fake.calls(); s != 1 {
				t.Fatalf("spin calls = %d, want 1", s)
			}
		})
	}
}

// TestSlotsErrorWithResultIsIgnored: whatever comes back alongside an error
// (a timeout included) is never acted on. One call, no retry, no reply.
func TestSlotsErrorWithResultIsIgnored(t *testing.T) {
	t.Parallel()
	for _, err := range []error{context.DeadlineExceeded, context.Canceled, errors.New("core-api: status 500")} {
		b, fake, _ := slotsBot(t)
		fake.spin, fake.err = winResponse(), err
		b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
		if got := drainSays(b); len(got) != 0 {
			t.Fatalf("%v: must be silent, got %q", err, got)
		}
		if s, _ := fake.calls(); s != 1 {
			t.Fatalf("%v: spin calls = %d, want exactly 1 (never retry a spin)", err, s)
		}
	}
}

// TestSlotsTimeoutNoRetryLateWinIgnored drives the real core-api client
// against a server that commits a winning spin only after the bot's timeout.
// The bot must give up silently, never re-send the spin, and never post the
// late win. Not parallel: it shortens the package-level slotsAPITimeout, and
// parallel tests only start once the sequential ones are done.
func TestSlotsTimeoutNoRetryLateWinIgnored(t *testing.T) {
	old := slotsAPITimeout
	slotsAPITimeout = 50 * time.Millisecond
	t.Cleanup(func() { slotsAPITimeout = old })

	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	var hits atomic.Int32
	release := make(chan struct{})
	served := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served)
		hits.Add(1)
		<-release // the spin "commits" after the bot has hung up
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(winResponse())
	}))
	t.Cleanup(srv.Close)

	client, err := api.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	b, _ := dispatchBot(&calls)
	b.coreAPI = client
	b.addTestCommand(slotsTrigger, builtinRegistry["slots"], 0)

	done := make(chan struct{})
	go func() {
		defer close(done)
		b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not give up after slotsAPITimeout")
	}

	close(release)
	<-served
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("timed-out spin must be silent (late win ignored), got %q", got)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("spin requests = %d, want exactly 1 (no retry)", n)
	}
}

func TestSlotsWinReplyIsSanitised(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.spin = winResponse()
	fake.spin.UnitName = "beans\n/ban someone " + strings.Repeat("x", 600)

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	got := onlySay(t, b)
	if strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) > maxChatReplyLen ||
		strings.HasPrefix(got, "/") || strings.HasPrefix(got, ".") {
		t.Fatalf("reply not sanitised: %q", got)
	}
}

func TestSlotsCooldownGate(t *testing.T) {
	t.Parallel()
	b, fake, clk := slotsBot(t)
	fake.spin = winResponse()

	// A spin, then a second spin straight away: one spin only.
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!slots 5", false))
	// Another chatter inside the 5s global window: blocked too.
	b.handleWebhookMessage(chatEvent("m3", "43", "bob", "!slots", false))
	if s, _ := fake.calls(); s != 1 {
		t.Fatalf("spins inside the cooldown = %d, want 1", s)
	}
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("replies = %q, want exactly one", got)
	}

	// After the global window: bob may spin, alice is still inside her 15s.
	clk.advance(defaultGlobalCooldown)
	b.handleWebhookMessage(chatEvent("m4", "42", "alice", "!slots", false))
	b.handleWebhookMessage(chatEvent("m5", "43", "bob", "!slots", false))
	if s, _ := fake.calls(); s != 2 {
		t.Fatalf("spins = %d, want 2 (bob only)", s)
	}
	if fake.spinReqs[1].ChatterLogin != "bob" {
		t.Fatalf("second spin was %q, want bob", fake.spinReqs[1].ChatterLogin)
	}
}

func TestBalanceReplyAndCooldown(t *testing.T) {
	t.Parallel()
	b, fake, clk := slotsBot(t)
	fake.balance = slots.BalanceResponse{Balance: 100, UnitName: "coins"}

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!balance", false))
	if got := onlySay(t, b); got != "@alice you have 100 coins" {
		t.Fatalf("balance reply = %q", got)
	}
	want := slots.BalanceRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"}
	if fake.balReqs[0] != want {
		t.Fatalf("balance request = %+v", fake.balReqs[0])
	}

	// cooldown_secs 10 applies to the whole channel: bob is blocked at 9s...
	clk.advance(9 * time.Second)
	b.handleWebhookMessage(chatEvent("m2", "43", "bob", "!balance", false))
	if _, n := fake.calls(); n != 1 {
		t.Fatalf("balance calls inside 10s = %d, want 1", n)
	}
	// ...and allowed after 10s.
	clk.advance(time.Second)
	b.handleWebhookMessage(chatEvent("m3", "43", "bob", "!balance", false))
	if _, n := fake.calls(); n != 2 {
		t.Fatalf("balance calls after 10s = %d, want 2", n)
	}
	if got := onlySay(t, b); got != "@bob you have 100 coins" {
		t.Fatalf("bob reply = %q", got)
	}
}

func TestBalanceErrorIsSilent(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.err = errors.New("core-api down")
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!balance", false))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("error must be silent, got %q", got)
	}
}

func TestSlotsIgnoresSelfAndNoReplyLogins(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.spin = winResponse()
	fake.balance = slots.BalanceResponse{Balance: 1, UnitName: "coins"}

	// The bot itself (BotId "1" in dispatchBot), by id and by login.
	b.handleWebhookMessage(chatEvent("m1", "1", "peanutbudderbot", "!slots", false))
	b.handleWebhookMessage(chatEvent("m2", "77", "peanutbudderbot", "!balance", false))
	// A known chat-bot service on the no-reply list.
	b.handleWebhookMessage(chatEvent("m3", "88", "nightbot", "!slots", false))
	b.handleWebhookMessage(chatEvent("m4", "88", "nightbot", "!balance", false))

	if s, n := fake.calls(); s != 0 || n != 0 {
		t.Fatalf("core-api called for bot/no-reply chatters: spins=%d balances=%d", s, n)
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied to bot/no-reply chatters: %q", got)
	}
}

func TestSlotsInactiveWithoutSeedRow(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, _ := dispatchBot(&calls)
	fake := &fakeSlotsAPI{spin: winResponse()}
	b.coreAPI = fake
	// No seed rows loaded: the handlers exist but nothing dispatches to them.
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots !balance", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!refill", false))
	b.handleWebhookMessage(chatEvent("m3", "42", "alice", "!slots 5", false))
	if s, n := fake.calls(); s != 0 || n != 0 || fake.refillCalls() != 0 {
		t.Fatalf("handlers ran without seed rows: spins=%d balances=%d refills=%d", s, n, fake.refillCalls())
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied without seed rows: %q", got)
	}
}

func TestParseSlotsBet(t *testing.T) {
	t.Parallel()
	// U+034F (combining grapheme joiner) and U+FF15 (fullwidth digit five),
	// built from code points so the source stays ASCII.
	cgj, fullwidth5 := string(rune(0x034F)), string(rune(0xFF15))
	valid := map[string]int64{
		"!slots 1":             1,
		"!slots 7":             7,
		"!SLOTS 50":            50,
		"!slots   25  ":        25,
		"!slots 007":           7,
		"!slots 1000000000000": slots.MaxAmount,
		"!slots 10 " + cgj:     10, // Chatterino's duplicate-dodge rune
		"  !slots 3":           3,
	}
	for text, want := range valid {
		bet, ok := parseSlotsBet(text)
		if !ok || bet == nil || *bet != want {
			t.Errorf("parseSlotsBet(%q) = %v, %v; want %d", text, bet, ok, want)
		}
	}
	for _, text := range []string{"!slots", "!slots   ", "gg !slots", "gg !slots 5", "!slots " + cgj} {
		if bet, ok := parseSlotsBet(text); !ok || bet != nil {
			t.Errorf("parseSlotsBet(%q) = %v, %v; want plain spin", text, bet, ok)
		}
	}
	for _, text := range []string{
		"!slots 0", "!slots -5", "!slots abc", "!slots 5.5", "!slots 1e3", "!slots 0x10",
		"!slots 1000000000001", "!slots 9223372036854775808", "!slots 99999999999999999999999",
		"!slots 5 10", "!slots 5 please", "!slots !balance", "!slots all", "!slots " + fullwidth5,
	} {
		if _, ok := parseSlotsBet(text); ok {
			t.Errorf("parseSlotsBet(%q) ok; want invalid", text)
		}
	}
}

func TestSlotsCustomBetSent(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.spin = slots.SpinResponse{Status: slots.StatusLose, Symbols: []string{"cherry", "lemon", "bell"}, Bet: 7, NewBalance: 93, UnitName: "coins", SpinID: "x"}
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots 7", false))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("custom-bet loss must be silent, got %q", got)
	}
	if len(fake.spinReqs) != 1 || fake.spinReqs[0].Bet == nil || *fake.spinReqs[0].Bet != 7 {
		t.Fatalf("spin requests = %+v, want one with bet 7", fake.spinReqs)
	}

	// A plain !slots sends no bet (the channel default applies server-side).
	b2, fake2, _ := slotsBot(t)
	fake2.spin = winResponse()
	b2.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	if len(fake2.spinReqs) != 1 || fake2.spinReqs[0].Bet != nil {
		t.Fatalf("plain spin request = %+v, want no bet", fake2.spinReqs)
	}
}

func TestSlotsCustomBetWinLine(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.spin = slots.SpinResponse{Status: slots.StatusWin, Symbols: []string{"bell", "bell", "bell"}, Bet: 7,
		Payout: 140, NewBalance: 233, UnitName: "coins", SpinID: "x", DefaultBet: 10, RefillAmount: 1000}
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots 7", false))
	if got := onlySay(t, b); got != "@alice hit the jackpot! +140 coins (balance: 233)" {
		t.Fatalf("win reply = %q", got)
	}
}

func TestSlotsInvalidInputUsageNoSpin(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"!slots abc", "!slots 0", "!slots -5", "!slots 99999999999999999999", "!slots 1000000000001",
		"!slots 5 10", "!slots !balance", "!slots !refill", "!slots 1.5",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := slotsBot(t)
			fake.spin = winResponse()
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", text, false))
			if got := onlySay(t, b); got != "@alice usage: !slots or !slots <amount>" {
				t.Fatalf("reply = %q", got)
			}
			if s, n := fake.calls(); s != 0 || n != 0 || fake.refillCalls() != 0 {
				t.Fatalf("invalid input reached core-api: spins=%d balances=%d refills=%d", s, n, fake.refillCalls())
			}
		})
	}
}

// TestSlotsUsageIsCooldownGated: a usage reply goes through the same gate as a
// spin, so bad input can't be used to flood chat.
func TestSlotsUsageIsCooldownGated(t *testing.T) {
	t.Parallel()
	b, fake, clk := slotsBot(t)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots abc", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!slots xyz", false))
	b.handleWebhookMessage(chatEvent("m3", "43", "bob", "!slots nope", false))
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("replies = %q, want one inside the cooldown", got)
	}
	clk.advance(defaultGlobalCooldown)
	fake.spin = winResponse()
	b.handleWebhookMessage(chatEvent("m4", "42", "alice", "!slots", false))
	if s, _ := fake.calls(); s != 0 {
		t.Fatalf("alice spun inside her per-user window after a usage reply: %d", s)
	}
}

func TestSlotsCantSpinReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
		resp slots.SpinResponse
		want string
	}{
		{"out of coins, plain", "!slots", insufficient(0, 10),
			"@alice you're out of coins! Slots costs 10 coins. Type !refill to get 1000 more."},
		{"out of coins, custom bet", "!slots 5", insufficient(0, 5),
			"@alice you're out of coins! Slots costs 10 coins. Type !refill to get 1000 more."},
		{"custom bet over balance", "!slots 50", insufficient(30, 50),
			"@alice you only have 30 coins."},
		{"explicit default bet with 1..9 is bet > balance", "!slots 10", insufficient(9, 10),
			"@alice you only have 9 coins."},
		{"plain with 9", "!slots", insufficient(9, 10),
			"@alice you only have 9 coins. Type !slots 9 to bet them all."},
		{"plain with 1", "!slots", insufficient(1, 10),
			"@alice you only have 1 coins. Type !slots 1 to bet them all."},
		{"channel settings and unit", "!slots", slots.SpinResponse{Status: slots.StatusInsufficientFunds, NewBalance: 0,
			UnitName: "beans", Bet: 25, DefaultBet: 25, RefillAmount: 1000},
			"@alice you're out of beans! Slots costs 25 beans. Type !refill to get 1000 more."},
		{"older core-api without settings fields", "!slots", slots.SpinResponse{Status: slots.StatusInsufficientFunds, NewBalance: 0, Bet: 10},
			"@alice you're out of coins! Slots costs 10 coins. Type !refill to get 1000 more."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := slotsBot(t)
			fake.spin = tc.resp
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", tc.text, false))
			if got := onlySay(t, b); got != tc.want {
				t.Fatalf("reply = %q\nwant    %q", got, tc.want)
			}
			if s, _ := fake.calls(); s != 1 {
				t.Fatalf("spin calls = %d, want 1", s)
			}
		})
	}
}

func TestRefillReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp slots.RefillResponse
		err  error
		want string // "" = silent
	}{
		{"refilled", slots.RefillResponse{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "coins"},
			nil, "@alice you got 1000 coins. Balance: 1000"},
		{"refilled custom unit", slots.RefillResponse{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "beans"},
			nil, "@alice you got 1000 beans. Balance: 1000"},
		{"not at zero", slots.RefillResponse{Status: slots.StatusNotEmpty, Balance: 37, UnitName: "coins"},
			nil, "@alice !refill only works when you have 0 coins. You have 37."},
		{"disabled", slots.RefillResponse{Status: slots.StatusDisabled, UnitName: "coins"}, nil, ""},
		{"unknown status", slots.RefillResponse{Status: "huh"}, nil, ""},
		{"api error", slots.RefillResponse{}, errors.New("core-api down"), ""},
		{"api error with result", slots.RefillResponse{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000}, context.DeadlineExceeded, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := slotsBot(t)
			fake.refill, fake.err = tc.resp, tc.err
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!refill", false))
			got := drainSays(b)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Fatalf("want silence, got %q", got)
			case tc.want != "" && (len(got) != 1 || got[0] != tc.want):
				t.Fatalf("replies = %q, want [%q]", got, tc.want)
			}
			if n := fake.refillCalls(); n != 1 {
				t.Fatalf("refill calls = %d, want exactly 1 (never retried)", n)
			}
			want := slots.RefillRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"}
			if fake.refillReqs[0] != want || !fake.hadTimeout {
				t.Fatalf("refill request = %+v (deadline %v)", fake.refillReqs[0], fake.hadTimeout)
			}
		})
	}
}

func TestRefillCooldown(t *testing.T) {
	t.Parallel()
	b, fake, clk := slotsBot(t)
	fake.refill = slots.RefillResponse{Status: slots.StatusNotEmpty, Balance: 5, UnitName: "coins"}
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!refill", false))
	clk.advance(9 * time.Second)
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!refill", false))
	if n := fake.refillCalls(); n != 1 {
		t.Fatalf("refill calls inside 10s = %d, want 1", n)
	}
	clk.advance(time.Second)
	b.handleWebhookMessage(chatEvent("m3", "42", "alice", "!refill", false))
	if n := fake.refillCalls(); n != 2 {
		t.Fatalf("refill calls after 10s = %d, want 2", n)
	}
	if got := drainSays(b); len(got) != 2 {
		t.Fatalf("replies = %q, want 2", got)
	}
}

func TestRefillIgnoresSelfAndNoReplyLogins(t *testing.T) {
	t.Parallel()
	b, fake, _ := slotsBot(t)
	fake.refill = slots.RefillResponse{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "coins"}
	b.handleWebhookMessage(chatEvent("m1", "1", "peanutbudderbot", "!refill", false))
	b.handleWebhookMessage(chatEvent("m2", "88", "nightbot", "!refill", false))
	b.handleWebhookMessage(chatEvent("m3", "88", "nightbot", "!slots 5", false))
	if fake.refillCalls() != 0 {
		t.Fatalf("refill called for bot/no-reply chatters")
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied to bot/no-reply chatters: %q", got)
	}
}

// TestSlotsRepliesAreSanitised: every new line goes through say(), so a
// hostile unit name can't become a chat command or exceed the length cap.
func TestSlotsRepliesAreSanitised(t *testing.T) {
	t.Parallel()
	hostile := "/ban x\n" + strings.Repeat("y", 600)
	check := func(t *testing.T, got string) {
		t.Helper()
		if strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) > maxChatReplyLen ||
			strings.HasPrefix(got, "/") || strings.HasPrefix(got, ".") {
			t.Fatalf("reply not sanitised: %q", got)
		}
	}
	b, fake, _ := slotsBot(t)
	fake.spin = insufficient(0, 10)
	fake.spin.UnitName = hostile
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots", false))
	check(t, onlySay(t, b))

	b2, fake2, _ := slotsBot(t)
	fake2.refill = slots.RefillResponse{Status: slots.StatusNotEmpty, Balance: 3, UnitName: hostile}
	b2.handleWebhookMessage(chatEvent("m1", "42", "alice", "!refill", false))
	check(t, onlySay(t, b2))
}
