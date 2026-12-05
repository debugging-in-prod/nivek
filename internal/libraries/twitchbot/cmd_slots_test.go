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
	err        error
	spinReqs   []slots.SpinRequest
	balReqs    []slots.BalanceRequest
	hadTimeout bool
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

// slotsBot is dispatchBot with the !slots (cooldown 0 = defaults) and
// !balance (cooldown 10) seed rows loaded and a fake core-api.
func slotsBot(t *testing.T) (*Bot, *fakeSlotsAPI, *fakeClock) {
	t.Helper()
	var calls atomic.Int32
	b, clk := dispatchBot(&calls)
	fake := &fakeSlotsAPI{}
	b.coreAPI = fake
	b.addTestCommand(slotsTrigger, builtinRegistry["slots"], 0)
	b.addTestCommand(balanceTrigger, builtinRegistry["balance"], 10)
	return b, fake, clk
}

func winResponse() slots.SpinResponse {
	return slots.SpinResponse{Status: slots.StatusWin, Symbols: []string{"seven", "seven", "seven"},
		Bet: 10, Payout: 200, NewBalance: 290, UnitName: "coins", SpinID: "abc"}
}

func TestSlotsRegistered(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"slots", "balance"} {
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
		{"lose", slots.SpinResponse{Status: slots.StatusLose, Symbols: []string{"cherry", "lemon", "bell"}, Bet: 10, NewBalance: 90, UnitName: "coins", SpinID: "x"}, nil},
		{"insufficient funds", slots.SpinResponse{Status: slots.StatusInsufficientFunds, Bet: 10, NewBalance: 3, UnitName: "coins"}, nil},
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

	// Same message twice, and a second spin straight away: one spin only.
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!slots !slots", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!slots", false))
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
	if s, n := fake.calls(); s != 0 || n != 0 {
		t.Fatalf("handlers ran without seed rows: spins=%d balances=%d", s, n)
	}
}
