package slots

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
)

var europeanRed = map[int]bool{
	1: true, 3: true, 5: true, 7: true, 9: true, 12: true, 14: true, 16: true, 18: true,
	19: true, 21: true, 23: true, 25: true, 27: true, 30: true, 32: true, 34: true, 36: true,
}

func TestRoulettePocketColor(t *testing.T) {
	t.Parallel()
	if got := RoulettePocketColor(0); got != RouletteColorGreen {
		t.Fatalf("0 = %q, want green", got)
	}
	reds, blacks := 0, 0
	for p := 1; p <= 36; p++ {
		want := RouletteColorBlack
		if europeanRed[p] {
			want = RouletteColorRed
			reds++
		} else {
			blacks++
		}
		if got := RoulettePocketColor(p); got != want {
			t.Errorf("pocket %d = %q, want %q", p, got, want)
		}
	}
	if reds != 18 || blacks != 18 {
		t.Fatalf("reds=%d blacks=%d, want 18/18", reds, blacks)
	}
}

// TestRouletteWinsEveryPocket checks every bet type against all 37 pockets.
func TestRouletteWinsEveryPocket(t *testing.T) {
	t.Parallel()
	for pocket := 0; pocket < RoulettePockets; pocket++ {
		for n := 0; n <= 36; n++ {
			if got := (RouletteBet{Type: RouletteBetStraight, Number: n}).Wins(pocket); got != (n == pocket) {
				t.Errorf("straight %d on pocket %d = %v", n, pocket, got)
			}
		}
		nonZero := pocket != 0
		cases := map[string]bool{
			RouletteBetRed:   nonZero && europeanRed[pocket],
			RouletteBetBlack: nonZero && !europeanRed[pocket],
			RouletteBetEven:  nonZero && pocket%2 == 0,
			RouletteBetOdd:   nonZero && pocket%2 == 1,
		}
		for typ, want := range cases {
			if got := (RouletteBet{Type: typ}).Wins(pocket); got != want {
				t.Errorf("%s on pocket %d = %v, want %v", typ, pocket, got, want)
			}
		}
	}
}

func TestRouletteZeroLosesAllOutsideBets(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{RouletteBetRed, RouletteBetBlack, RouletteBetEven, RouletteBetOdd} {
		if (RouletteBet{Type: typ}).Wins(0) {
			t.Errorf("%s must lose on 0", typ)
		}
	}
	if !(RouletteBet{Type: RouletteBetStraight, Number: 0}).Wins(0) {
		t.Fatal("straight 0 must win on 0")
	}
}

func TestRoulettePayout(t *testing.T) {
	t.Parallel()
	straight := RouletteBet{Type: RouletteBetStraight, Number: 17}
	cases := []struct {
		name string
		bet  int64
		sel  RouletteBet
		want int64
	}{
		{"straight 1", 1, straight, 36},
		{"straight 100", 100, straight, 3600},
		{"straight 0 pocket", 50, RouletteBet{Type: RouletteBetStraight}, 1800},
		{"red", 100, RouletteBet{Type: RouletteBetRed}, 200},
		{"black", 7, RouletteBet{Type: RouletteBetBlack}, 14},
		{"even", 33, RouletteBet{Type: RouletteBetEven}, 66},
		{"odd", 1, RouletteBet{Type: RouletteBetOdd}, 2},
		{"max amount straight", MaxAmount, straight, MaxAmount * 36},
		{"zero bet", 0, straight, 0},
		{"negative bet", -5, straight, 0},
		// 36 * MaxInt64 overflows 64 bits: the 128-bit product caps.
		{"overflow caps", math.MaxInt64, straight, math.MaxInt64},
		{"overflow caps outside", math.MaxInt64, RouletteBet{Type: RouletteBetRed}, math.MaxInt64},
		{"just under cap", math.MaxInt64 / 36, straight, (math.MaxInt64 / 36) * 36},
		{"just over cap", math.MaxInt64/36 + 1, straight, math.MaxInt64},
	}
	for _, tc := range cases {
		if got := RoulettePayout(tc.bet, tc.sel); got != tc.want {
			t.Errorf("%s: RoulettePayout(%d, %+v) = %d, want %d", tc.name, tc.bet, tc.sel, got, tc.want)
		}
	}
}

func TestParseRouletteBet(t *testing.T) {
	t.Parallel()
	good := []struct {
		typ, val string
		want     RouletteBet
	}{
		{"straight", "0", RouletteBet{Type: RouletteBetStraight, Number: 0}},
		{"straight", "36", RouletteBet{Type: RouletteBetStraight, Number: 36}},
		{"STRAIGHT", " 07 ", RouletteBet{Type: RouletteBetStraight, Number: 7}},
		{"red", "red", RouletteBet{Type: RouletteBetRed}},
		{"Black", "BLACK", RouletteBet{Type: RouletteBetBlack}},
		{"even", "even", RouletteBet{Type: RouletteBetEven}},
		{"odd", "odd", RouletteBet{Type: RouletteBetOdd}},
	}
	for _, tc := range good {
		got, err := ParseRouletteBet(tc.typ, tc.val)
		if err != nil || got != tc.want {
			t.Errorf("ParseRouletteBet(%q, %q) = %+v, %v; want %+v", tc.typ, tc.val, got, err, tc.want)
		}
	}
	bad := [][2]string{
		{"straight", "37"}, {"straight", "-1"}, {"straight", "+5"}, {"straight", ""},
		{"straight", "red"}, {"straight", "100"}, {"straight", "1.5"},
		{"red", "black"}, {"red", ""}, {"odd", "1"},
		{"green", "green"}, {"", ""}, {"column", "1"},
	}
	for _, tc := range bad {
		if _, err := ParseRouletteBet(tc[0], tc[1]); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("ParseRouletteBet(%q, %q) err = %v, want ErrInvalidRequest", tc[0], tc[1], err)
		}
	}
	if v := (RouletteBet{Type: RouletteBetStraight, Number: 0}).Value(); v != "0" {
		t.Fatalf("straight 0 value = %q", v)
	}
	if v := (RouletteBet{Type: RouletteBetOdd}).Value(); v != "odd" {
		t.Fatalf("odd value = %q", v)
	}
}

func TestParseRouletteSelection(t *testing.T) {
	t.Parallel()
	good := map[string]RouletteBet{
		"0": {Type: RouletteBetStraight}, "17": {Type: RouletteBetStraight, Number: 17},
		"36": {Type: RouletteBetStraight, Number: 36}, "RED": {Type: RouletteBetRed},
		"black": {Type: RouletteBetBlack}, "Even": {Type: RouletteBetEven}, "odd": {Type: RouletteBetOdd},
	}
	for in, want := range good {
		if got, ok := ParseRouletteSelection(in); !ok || got != want {
			t.Errorf("ParseRouletteSelection(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "37", "-1", "+3", "green", "straight", "redd", "100", "1st12"} {
		if _, ok := ParseRouletteSelection(in); ok {
			t.Errorf("ParseRouletteSelection(%q) ok, want rejected", in)
		}
	}
}

func TestValidateRouletteSpinRequest(t *testing.T) {
	t.Parallel()
	ok := RouletteSpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice", Bet: 100, BetType: "red", BetValue: "red"}
	if sel, err := ValidateRouletteSpinRequest(ok); err != nil || sel.Type != RouletteBetRed {
		t.Fatalf("valid request: %+v, %v", sel, err)
	}
	mut := func(f func(*RouletteSpinRequest)) RouletteSpinRequest { r := ok; f(&r); return r }
	bad := map[string]RouletteSpinRequest{
		"no channel":     mut(func(r *RouletteSpinRequest) { r.ChannelTwitchID = "" }),
		"no chatter":     mut(func(r *RouletteSpinRequest) { r.ChatterTwitchID = "" }),
		"no login":       mut(func(r *RouletteSpinRequest) { r.ChatterLogin = "" }),
		"zero bet":       mut(func(r *RouletteSpinRequest) { r.Bet = 0 }),
		"negative bet":   mut(func(r *RouletteSpinRequest) { r.Bet = -1 }),
		"huge bet":       mut(func(r *RouletteSpinRequest) { r.Bet = MaxAmount + 1 }),
		"bad type":       mut(func(r *RouletteSpinRequest) { r.BetType = "green" }),
		"mismatch value": mut(func(r *RouletteSpinRequest) { r.BetValue = "black" }),
		"straight 37":    mut(func(r *RouletteSpinRequest) { r.BetType, r.BetValue = "straight", "37" }),
	}
	for name, r := range bad {
		if _, err := ValidateRouletteSpinRequest(r); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", name, err)
		}
	}
}

func ledgerReasons(store *fakeStore, ch, chatter string) ([]string, int64) {
	var reasons []string
	var sum int64
	for _, e := range store.ledgerFor(ch, chatter) {
		reasons = append(reasons, e.Reason)
		sum += e.Delta
	}
	return reasons, sum
}

func TestRouletteStraightWinPays36x(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	r := &scriptRoller{script: []int{17}}
	svc := testService(store, r)

	res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "Alice", 10, RouletteBet{Type: RouletteBetStraight, Number: 17})
	if err != nil {
		t.Fatal(err)
	}
	// 100 start - 10 bet + 360 gross.
	if res.Status != RouletteResultWin || res.Pocket != 17 || res.Color != RouletteColorBlack ||
		res.Payout != 360 || res.NewBalance != 450 || res.Bet != 10 {
		t.Fatalf("result = %+v", res)
	}
	if res.SpinID == "" || res.UnitName != "coins" || res.DisplayName != "Alice" || !res.CreatedAt.Equal(fixedNow) {
		t.Fatalf("metadata = %+v", res)
	}
	if b, _ := store.balance("c1", "u1"); b != 450 {
		t.Fatalf("stored balance = %d", b)
	}
	reasons, sum := ledgerReasons(store, "c1", "u1")
	if fmt.Sprint(reasons) != fmt.Sprint([]string{ReasonStartGrant, ReasonRouletteBet, ReasonRouletteWin}) || sum != 450 {
		t.Fatalf("ledger reasons=%v sum=%d", reasons, sum)
	}
	led := store.ledgerFor("c1", "u1")
	if *led[1].SpinID != res.SpinID || *led[2].SpinID != res.SpinID || led[1].Delta != -10 || led[2].Delta != 360 {
		t.Fatalf("ledger rows = %+v", led)
	}
	if r.count() != 1 {
		t.Fatalf("rolls = %d, want exactly 1 (one pocket)", r.count())
	}
}

func TestRouletteOutsideBets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		sel     RouletteBet
		pocket  int
		win     bool
		color   string
		balance int64
	}{
		{"red wins on 1", RouletteBet{Type: RouletteBetRed}, 1, true, RouletteColorRed, 120},
		{"red loses on 2", RouletteBet{Type: RouletteBetRed}, 2, false, RouletteColorBlack, 80},
		{"black wins on 2", RouletteBet{Type: RouletteBetBlack}, 2, true, RouletteColorBlack, 120},
		{"black loses on 36", RouletteBet{Type: RouletteBetBlack}, 36, false, RouletteColorRed, 80},
		{"even wins on 36", RouletteBet{Type: RouletteBetEven}, 36, true, RouletteColorRed, 120},
		{"even loses on 35", RouletteBet{Type: RouletteBetEven}, 35, false, RouletteColorBlack, 80},
		{"odd wins on 35", RouletteBet{Type: RouletteBetOdd}, 35, true, RouletteColorBlack, 120},
		{"odd loses on 10", RouletteBet{Type: RouletteBetOdd}, 10, false, RouletteColorBlack, 80},
		{"red loses on 0", RouletteBet{Type: RouletteBetRed}, 0, false, RouletteColorGreen, 80},
		{"black loses on 0", RouletteBet{Type: RouletteBetBlack}, 0, false, RouletteColorGreen, 80},
		{"even loses on 0", RouletteBet{Type: RouletteBetEven}, 0, false, RouletteColorGreen, 80},
		{"odd loses on 0", RouletteBet{Type: RouletteBetOdd}, 0, false, RouletteColorGreen, 80},
		{"straight 0 wins on 0", RouletteBet{Type: RouletteBetStraight}, 0, true, RouletteColorGreen, 80 + 720},
		{"straight 5 loses on 6", RouletteBet{Type: RouletteBetStraight, Number: 5}, 6, false, RouletteColorBlack, 80},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			svc := testService(store, &scriptRoller{script: []int{tc.pocket}})
			res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 20, tc.sel)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, wantReasons := RouletteResultLoss, []string{ReasonStartGrant, ReasonRouletteBet}
			var wantPayout int64
			if tc.win {
				wantStatus = RouletteResultWin
				wantReasons = append(wantReasons, ReasonRouletteWin)
				wantPayout = RoulettePayout(20, tc.sel)
			}
			if res.Status != wantStatus || res.Pocket != tc.pocket || res.Color != tc.color ||
				res.Payout != wantPayout || res.NewBalance != tc.balance {
				t.Fatalf("result = %+v", res)
			}
			reasons, sum := ledgerReasons(store, "c1", "u1")
			if fmt.Sprint(reasons) != fmt.Sprint(wantReasons) || sum != tc.balance {
				t.Fatalf("ledger reasons=%v sum=%d", reasons, sum)
			}
		})
	}
}

func TestRouletteInsufficientFundsNoDebitNoRoll(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	r := &scriptRoller{}
	svc := testService(store, r)

	res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 101, RouletteBet{Type: RouletteBetRed})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusInsufficientFunds || res.NewBalance != 100 || res.SpinID != "" || res.Payout != 0 || res.IsSpin() {
		t.Fatalf("result = %+v", res)
	}
	if r.count() != 0 {
		t.Fatalf("rolls = %d, want 0", r.count())
	}
	reasons, sum := ledgerReasons(store, "c1", "u1")
	if fmt.Sprint(reasons) != fmt.Sprint([]string{ReasonStartGrant}) || sum != 100 {
		t.Fatalf("only the lazy grant may be written: reasons=%v sum=%d", reasons, sum)
	}

	// Exactly the balance is allowed.
	res, err = svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 100, RouletteBet{Type: RouletteBetRed})
	if err != nil || !res.IsSpin() {
		t.Fatalf("bet == balance: %+v, %v", res, err)
	}
}

func TestRouletteZeroBalanceInsufficient(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 0
	svc := testService(store, &scriptRoller{})
	res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 1, RouletteBet{Type: RouletteBetOdd})
	if err != nil || res.Status != StatusInsufficientFunds || res.NewBalance != 0 || res.RefillAmount != DefaultRefill {
		t.Fatalf("result = %+v, %v", res, err)
	}
}

func TestRouletteDisabledTouchesNothing(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	s := DefaultSettings()
	s.SlotsEnabled = false
	store.settings["c1"] = s
	r := &scriptRoller{}
	svc := testService(store, r)

	res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 10, RouletteBet{Type: RouletteBetRed})
	if err != nil || res.Status != StatusDisabled || res.IsSpin() {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if _, ok := store.balance("c1", "u1"); ok || r.count() != 0 || len(store.ledger) != 0 {
		t.Fatal("disabled roulette must not create a balance, roll, or write the ledger")
	}
}

func TestRouletteRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, &scriptRoller{})
	cases := []struct {
		bet int64
		sel RouletteBet
	}{
		{0, RouletteBet{Type: RouletteBetRed}},
		{-10, RouletteBet{Type: RouletteBetRed}},
		{MaxAmount + 1, RouletteBet{Type: RouletteBetRed}},
		{10, RouletteBet{Type: RouletteBetStraight, Number: 37}},
		{10, RouletteBet{Type: RouletteBetStraight, Number: -1}},
		{10, RouletteBet{Type: "green"}},
		{10, RouletteBet{}},
	}
	for _, tc := range cases {
		if _, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", tc.bet, tc.sel); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("bet %d sel %+v: err = %v, want ErrInvalidRequest", tc.bet, tc.sel, err)
		}
	}
	if len(store.ledger) != 0 || len(store.balances) != 0 {
		t.Fatal("invalid input touched the store")
	}
}

func TestRouletteRollsBackOnLedgerError(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 50
	store.txErr = errors.New("ledger write failed")
	svc := testService(store, &scriptRoller{script: []int{1}})

	if _, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 10, RouletteBet{Type: RouletteBetRed}); err == nil {
		t.Fatal("want error")
	}
	if b, _ := store.balance("c1", "u1"); b != 50 || len(store.ledger) != 0 {
		t.Fatalf("rollback failed: balance %d, ledger %d rows", b, len(store.ledger))
	}
}

// TestRouletteWinSaturates: a win that would overflow the balance caps at
// MaxInt64, and the ledger still sums to the balance.
func TestRouletteWinSaturates(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	start := int64(math.MaxInt64 - 5)
	store.balances[key("c1", "u1")] = start
	store.ledger = append(store.ledger, LedgerEntry{ChannelTwitchID: "c1", ChatterTwitchID: "u1", Delta: start, BalanceAfter: start})
	svc := testService(store, &scriptRoller{script: []int{3}})

	res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", MaxAmount, RouletteBet{Type: RouletteBetStraight, Number: 3})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != RouletteResultWin || res.NewBalance != math.MaxInt64 || res.Payout != MaxAmount*36 {
		t.Fatalf("result = %+v", res)
	}
	if _, sum := ledgerReasons(store, "c1", "u1"); sum != math.MaxInt64 {
		t.Fatalf("ledger sum %d != balance %d", sum, int64(math.MaxInt64))
	}
}

// TestRouletteNoDoubleSpend: two concurrent all-in bets on a balance that
// covers only one. Exactly one spins; the other is insufficient funds.
func TestRouletteNoDoubleSpend(t *testing.T) {
	t.Parallel()
	for range 50 {
		store := newFakeStore()
		store.balances[key("c1", "u1")] = 100
		// Pocket 2 (black): a red bet always loses, so the first spin leaves 0.
		svc := testService(store, &scriptRoller{script: []int{2, 2}})

		var wg sync.WaitGroup
		results := make([]RouletteResult, 2)
		for i := range results {
			wg.Go(func() {
				res, err := svc.SpinRoulette(context.Background(), "c1", "u1", "alice", "", 100, RouletteBet{Type: RouletteBetRed})
				if err != nil {
					t.Error(err)
				}
				results[i] = res
			})
		}
		wg.Wait()

		spins, broke := 0, 0
		for _, r := range results {
			switch r.Status {
			case RouletteResultLoss:
				spins++
			case StatusInsufficientFunds:
				broke++
			}
		}
		if spins != 1 || broke != 1 {
			t.Fatalf("results = %+v, want one spin and one insufficient", results)
		}
		if b, _ := store.balance("c1", "u1"); b != 0 {
			t.Fatalf("balance = %d, want 0", b)
		}
	}
}

func TestRouletteConcurrentSpinsNeverNegative(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, CryptoRoller{})
	ctx := context.Background()
	bets := []RouletteBet{
		{Type: RouletteBetRed}, {Type: RouletteBetBlack}, {Type: RouletteBetEven},
		{Type: RouletteBetOdd}, {Type: RouletteBetStraight, Number: 0}, {Type: RouletteBetStraight, Number: 17},
	}

	var wg sync.WaitGroup
	var spins, broke atomic.Int64
	for w := range 32 {
		wg.Go(func() {
			for i := range 10 {
				res, err := svc.SpinRoulette(ctx, "c1", "u1", "alice", "", 7, bets[(w+i)%len(bets)])
				if err != nil {
					t.Error(err)
					return
				}
				switch res.Status {
				case RouletteResultWin, RouletteResultLoss:
					spins.Add(1)
					if res.Pocket < 0 || res.Pocket > 36 || res.Color != RoulettePocketColor(res.Pocket) {
						t.Errorf("bad pocket/color %d/%s", res.Pocket, res.Color)
					}
				case StatusInsufficientFunds:
					broke.Add(1)
				}
				if res.NewBalance < 0 {
					t.Errorf("negative balance %d", res.NewBalance)
				}
			}
		})
	}
	wg.Wait()

	final, _ := store.balance("c1", "u1")
	_, sum := ledgerReasons(store, "c1", "u1")
	if final < 0 || sum != final {
		t.Fatalf("final balance %d, ledger sum %d", final, sum)
	}
	if spins.Load()+broke.Load() != 320 || spins.Load() < 14 {
		t.Fatalf("spins=%d broke=%d", spins.Load(), broke.Load())
	}
}

func TestCryptoRollerCoversAllPockets(t *testing.T) {
	t.Parallel()
	seen := map[int]bool{}
	for i := 0; i < 20000 && len(seen) < RoulettePockets; i++ {
		p := CryptoRoller{}.Intn(RoulettePockets)
		if p < 0 || p >= RoulettePockets {
			t.Fatalf("pocket %d out of range", p)
		}
		seen[p] = true
	}
	if len(seen) != RoulettePockets {
		t.Fatalf("saw %d of %d pockets", len(seen), RoulettePockets)
	}
}
