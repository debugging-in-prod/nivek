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

// fakeRouletteAPI implements RouletteSpin of api.CoreAPIClient. Any other
// method panics via the nil embedded interface.
type fakeRouletteAPI struct {
	api.CoreAPIClient
	mu         sync.Mutex
	resp       slots.RouletteSpinResponse
	err        error
	reqs       []slots.RouletteSpinRequest
	hadTimeout bool
}

func (f *fakeRouletteAPI) RouletteSpin(ctx context.Context, req slots.RouletteSpinRequest) (slots.RouletteSpinResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.hadTimeout = ctx.Deadline()
	f.reqs = append(f.reqs, req)
	return f.resp, f.err
}

func (f *fakeRouletteAPI) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

// rouletteBot is dispatchBot with the !roulette seed row (cooldown 0 =
// defaults) and !balance loaded, and a fake core-api.
func rouletteBot(t *testing.T) (*Bot, *fakeRouletteAPI, *fakeClock) {
	t.Helper()
	var calls atomic.Int32
	b, clk := dispatchBot(&calls)
	fake := &fakeRouletteAPI{}
	b.coreAPI = fake
	b.addTestCommand(rouletteTrigger, builtinRegistry["roulette"], 0)
	b.addTestCommand(balanceTrigger, builtinRegistry["balance"], 10)
	return b, fake, clk
}

func rouletteWin() slots.RouletteSpinResponse {
	return slots.RouletteSpinResponse{Status: slots.RouletteResultWin, SpinID: "abc", BetType: "straight", BetValue: "17",
		Pocket: 17, Color: "black", Bet: 100, Payout: 3600, NewBalance: 4500, UnitName: "coins", RefillAmount: 1000}
}

func rouletteLoss() slots.RouletteSpinResponse {
	return slots.RouletteSpinResponse{Status: slots.RouletteResultLoss, SpinID: "def", BetType: "red", BetValue: "red",
		Pocket: 0, Color: "green", Bet: 100, NewBalance: 900, UnitName: "coins", RefillAmount: 1000}
}

func TestRouletteRegistered(t *testing.T) {
	t.Parallel()
	if _, ok := builtinRegistry["roulette"]; !ok {
		t.Fatal(`builtinRegistry is missing "roulette"; its seed row would stay inactive`)
	}
}

func TestParseRouletteArgs(t *testing.T) {
	t.Parallel()
	straight := func(n int) slots.RouletteBet { return slots.RouletteBet{Type: slots.RouletteBetStraight, Number: n} }
	good := []struct {
		text   string
		amount int64
		sel    slots.RouletteBet
	}{
		{"!roulette 100 red", 100, slots.RouletteBet{Type: "red"}},
		{"!roulette 50 17", 50, straight(17)},
		{"!roulette 1 0", 1, straight(0)},
		{"!roulette 10 36", 10, straight(36)},
		{"!ROULETTE 25 Black", 25, slots.RouletteBet{Type: "black"}},
		{"  !roulette   5   EVEN  ", 5, slots.RouletteBet{Type: "even"}},
		{"!roulette 1000000000000 odd", slots.MaxAmount, slots.RouletteBet{Type: "odd"}},
		// Reverse order.
		{"!roulette red 100", 100, slots.RouletteBet{Type: "red"}},
		{"!roulette odd 7", 7, slots.RouletteBet{Type: "odd"}},
		// Two numbers: the first is the amount...
		{"!roulette 10 20", 10, straight(20)},
		// ...unless that reading is impossible (100 is not a pocket).
		{"!roulette 17 100", 100, straight(17)},
		{"!roulette 0 50", 50, straight(0)},
		// Invisible characters are stripped.
		{"!roulette 100​ red", 100, slots.RouletteBet{Type: "red"}},
	}
	for _, tc := range good {
		amount, sel, ok := parseRouletteArgs(tc.text)
		if !ok || amount != tc.amount || sel != tc.sel {
			t.Errorf("parseRouletteArgs(%q) = %d, %+v, %v; want %d, %+v", tc.text, amount, sel, ok, tc.amount, tc.sel)
		}
	}
	for _, text := range []string{
		"!roulette",
		"!roulette 100",
		"!roulette red",
		"!roulette 100 green",
		"!roulette 100 37",
		"!roulette 0 red",
		"!roulette -5 red",
		"!roulette +5 red",
		"!roulette 1.5 red",
		"!roulette 1000000000001 red",
		"!roulette 99999999999999999999 red",
		"!roulette red black",
		"!roulette 100 red extra",
		"!roulette 100 red !balance",
		"!roulette 37 100",
		"!roulettex 100 red",
		"hey !roulette 100 red",
		"!roulette red red",
	} {
		if amount, sel, ok := parseRouletteArgs(text); ok {
			t.Errorf("parseRouletteArgs(%q) = %d, %+v, ok; want rejected", text, amount, sel)
		}
	}
}

func TestRouletteSendsRequestAndRepliesOnce(t *testing.T) {
	t.Parallel()
	b, fake, _ := rouletteBot(t)
	fake.resp = rouletteWin()

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 17", false))
	if got := onlySay(t, b); got != "@alice hit 17 black! +3600 coins paid out (balance: 4500)" {
		t.Fatalf("win reply = %q", got)
	}
	want := slots.RouletteSpinRequest{ChannelTwitchID: "9", ChannelLogin: "somechannel", ChatterTwitchID: "42",
		ChatterLogin: "alice", ChatterDisplayName: "alice", Bet: 100, BetType: "straight", BetValue: "17"}
	if len(fake.reqs) != 1 || fake.reqs[0] != want {
		t.Fatalf("requests = %+v, want [%+v]", fake.reqs, want)
	}
	if !fake.hadTimeout {
		t.Fatal("spin call on the message path must carry a deadline")
	}
}

func TestRouletteReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp slots.RouletteSpinResponse
		want string
	}{
		// Payout is the gross amount credited (stake back + winnings).
		{"even-money win", slots.RouletteSpinResponse{Status: slots.RouletteResultWin, BetType: "red", BetValue: "red",
			Pocket: 1, Color: "red", Bet: 100, Payout: 200, NewBalance: 1100, UnitName: "coins"},
			"@alice hit 1 red! +200 coins paid out (balance: 1100)"},
		{"win old core-api", slots.RouletteSpinResponse{Status: slots.RouletteResultWin, Pocket: 1, Color: "red", Bet: 100, Payout: 200, NewBalance: 1100},
			"@alice hit 1 red! +200 coins paid out (balance: 1100)"},
		{"insufficient", slots.RouletteSpinResponse{Status: slots.StatusInsufficientFunds, Bet: 100, NewBalance: 40, UnitName: "coins"},
			"@alice you only have 40 coins."},
		{"broke", slots.RouletteSpinResponse{Status: slots.StatusInsufficientFunds, Bet: 100, NewBalance: 0, UnitName: "coins", RefillAmount: 1000},
			"@alice you're out of coins! Type !refill to get 1000 more."},
		{"broke old core-api", slots.RouletteSpinResponse{Status: slots.StatusInsufficientFunds, Bet: 100}, "@alice you're out of coins! Type !refill to get 1000 more."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := rouletteBot(t)
			fake.resp = tc.resp
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
			if got := onlySay(t, b); got != tc.want {
				t.Fatalf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRouletteSilentOutcomes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		resp slots.RouletteSpinResponse
		err  error
	}{
		"loss":           {rouletteLoss(), nil},
		"disabled":       {slots.RouletteSpinResponse{Status: slots.StatusDisabled}, nil},
		"unknown status": {slots.RouletteSpinResponse{Status: "jackpot?"}, nil},
		"api error":      {rouletteWin(), errors.New("core-api: status 500")},
		"timeout":        {rouletteWin(), context.DeadlineExceeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := rouletteBot(t)
			fake.resp, fake.err = tc.resp, tc.err
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
			if got := drainSays(b); len(got) != 0 {
				t.Fatalf("must be silent, got %q", got)
			}
			if fake.calls() != 1 {
				t.Fatalf("spin calls = %d, want exactly 1 (never retry)", fake.calls())
			}
		})
	}
}

// A losing spin posts nothing at all (like !slots; the overlay shows it): the
// bot's send queue stays empty for every kind of losing bet, and the spin
// still ran exactly once.
func TestRouletteLossSendsNothing(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"!roulette 100 red", "!roulette 100 black", "!roulette 100 even", "!roulette 100 odd", "!roulette 100 17", "!roulette red 100"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := rouletteBot(t)
			fake.resp = rouletteLoss()
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", text, false))
			if got := drainSays(b); len(got) != 0 {
				t.Fatalf("losing spin sent %d chat message(s): %q; want none", len(got), got)
			}
			if fake.calls() != 1 {
				t.Fatalf("spin calls = %d, want 1", fake.calls())
			}
		})
	}
	if got := rouletteReply("alice", rouletteLoss()); got != "" {
		t.Fatalf("rouletteReply(loss) = %q, want silence", got)
	}
}

func TestRouletteInvalidInputUsageNoSpin(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"!roulette", "!roulette 100", "!roulette 100 green", "!roulette 0 red", "!roulette 100 red !balance"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			b, fake, _ := rouletteBot(t)
			b.handleWebhookMessage(chatEvent("m1", "42", "alice", text, false))
			if got := onlySay(t, b); got != "@alice usage: !roulette <amount> <red|black|even|odd|0-36>" {
				t.Fatalf("reply = %q", got)
			}
			if fake.calls() != 0 {
				t.Fatal("invalid input must never reach core-api")
			}
		})
	}
}

// A !roulette later in a message goes through the word scan (still gated) and
// gets the usage line, never a spin.
func TestRouletteMidMessageIsUsageOnly(t *testing.T) {
	t.Parallel()
	b, fake, _ := rouletteBot(t)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "try !roulette 100 red", false))
	if got := drainSays(b); len(got) > 1 {
		t.Fatalf("replies = %q, want at most one", got)
	}
	if fake.calls() != 0 {
		t.Fatal("a mid-message !roulette must not spin")
	}
}

func TestRouletteCooldownGate(t *testing.T) {
	t.Parallel()
	b, fake, clk := rouletteBot(t)
	fake.resp = rouletteWin()

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!roulette 100 red", false))
	b.handleWebhookMessage(chatEvent("m3", "43", "bob", "!roulette 5 odd", false))
	// Bad input is gated too: it can't be used to spam usage lines.
	b.handleWebhookMessage(chatEvent("m4", "44", "carol", "!roulette", false))
	if fake.calls() != 1 {
		t.Fatalf("spins inside the cooldown = %d, want 1", fake.calls())
	}
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("replies = %q, want exactly one", got)
	}

	// After the global window: bob may spin, alice is still in her per-user window.
	clk.advance(defaultGlobalCooldown)
	b.handleWebhookMessage(chatEvent("m5", "42", "alice", "!roulette 100 red", false))
	b.handleWebhookMessage(chatEvent("m6", "43", "bob", "!roulette 5 odd", false))
	if fake.calls() != 2 || fake.reqs[1].ChatterLogin != "bob" {
		t.Fatalf("spins = %+v, want alice then bob", fake.reqs)
	}
}

func TestRouletteIgnoresSelfAndNoReplyLogins(t *testing.T) {
	t.Parallel()
	b, fake, _ := rouletteBot(t)
	fake.resp = rouletteWin()
	b.handleWebhookMessage(chatEvent("m1", "1", "peanutbudderbot", "!roulette 100 red", false))
	b.handleWebhookMessage(chatEvent("m2", "88", "nightbot", "!roulette 100 red", false))
	if fake.calls() != 0 || len(drainSays(b)) != 0 {
		t.Fatal("roulette must ignore the bot itself and no-reply logins")
	}
}

func TestRouletteInactiveWithoutSeedRow(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, _ := dispatchBot(&calls)
	fake := &fakeRouletteAPI{resp: rouletteWin()}
	b.coreAPI = fake
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
	if fake.calls() != 0 || len(drainSays(b)) != 0 {
		t.Fatal("without its seed row !roulette must do nothing")
	}
}

func TestRouletteRepliesAreSanitised(t *testing.T) {
	t.Parallel()
	b, fake, _ := rouletteBot(t)
	fake.resp = rouletteWin()
	fake.resp.UnitName = "/ban x\n" + strings.Repeat("y", 600)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
	got := onlySay(t, b)
	if strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) > maxChatReplyLen ||
		strings.HasPrefix(got, "/") || strings.HasPrefix(got, ".") {
		t.Fatalf("reply not sanitised: %q", got)
	}
}

// TestRouletteTimeoutNoRetryLateResultIgnored drives the real core-api client
// against a server that answers only after the bot's timeout: one request,
// no retry, no late reply. Not parallel: it shortens slotsAPITimeout.
func TestRouletteTimeoutNoRetryLateResultIgnored(t *testing.T) {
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
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rouletteWin())
	}))
	t.Cleanup(srv.Close)

	client, err := api.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	b, _ := dispatchBot(&calls)
	b.coreAPI = client
	b.addTestCommand(rouletteTrigger, builtinRegistry["roulette"], 0)

	done := make(chan struct{})
	go func() {
		defer close(done)
		b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!roulette 100 red", false))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not give up after slotsAPITimeout")
	}

	close(release)
	<-served
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("timed-out spin must be silent, got %q", got)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("spin requests = %d, want exactly 1 (no retry)", n)
	}
}
