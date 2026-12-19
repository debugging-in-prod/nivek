package slots

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeStore is an in-memory Store. InTx holds one mutex for the whole
// transaction (a stand-in for the row lock) and rolls back on error, and
// SetBalance rejects a negative balance like the DB CHECK does.
type fakeStore struct {
	mu       sync.Mutex
	settings map[string]Settings
	balances map[string]int64
	ledger   []LedgerEntry
	txErr    error // returned by the next AppendLedger, to test rollback

	top      map[string][]LeaderboardEntry // canned TopBalances per channel
	topErr   error
	topLimit int // limit passed to the last TopBalances

	// channelPoints backs LoadChannelPointsSettings (channel_points_test.go).
	channelPoints map[string]ChannelPointsSettings
}

func newFakeStore() *fakeStore {
	return &fakeStore{settings: map[string]Settings{}, balances: map[string]int64{}}
}

func key(ch, chatter string) string { return ch + "\x00" + chatter }

func (f *fakeStore) LoadSettings(_ context.Context, ch string) (Settings, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.settings[ch]
	return s, ok, nil
}

func (f *fakeStore) InTx(_ context.Context, fn func(tx Tx) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	saved := maps.Clone(f.balances)
	savedLen := len(f.ledger)
	if err := fn(fakeTx{f}); err != nil {
		f.balances = saved
		f.ledger = f.ledger[:savedLen]
		return err
	}
	return nil
}

type fakeTx struct{ f *fakeStore }

func (t fakeTx) EnsureBalance(ch, chatter, _ string, start int64) (bool, error) {
	if _, ok := t.f.balances[key(ch, chatter)]; ok {
		return false, nil
	}
	t.f.balances[key(ch, chatter)] = start
	return true, nil
}

func (t fakeTx) LockBalance(ch, chatter string) (int64, error) {
	b, ok := t.f.balances[key(ch, chatter)]
	if !ok {
		return 0, errors.New("no row")
	}
	return b, nil
}

func (t fakeTx) SetBalance(ch, chatter, _ string, balance int64) error {
	if balance < 0 {
		return errors.New("check constraint: balance >= 0")
	}
	t.f.balances[key(ch, chatter)] = balance
	return nil
}

func (t fakeTx) AppendLedger(e LedgerEntry) error {
	if t.f.txErr != nil {
		err := t.f.txErr
		t.f.txErr = nil
		return err
	}
	t.f.ledger = append(t.f.ledger, e)
	return nil
}

// TopBalances returns the canned list for the channel (the SQL ordering itself
// is covered by the integration test), truncated to limit, and records limit.
func (f *fakeStore) TopBalances(_ context.Context, ch string, limit int) ([]LeaderboardEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.topLimit = limit
	if f.topErr != nil {
		return nil, f.topErr
	}
	out := f.top[ch]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) balance(ch, chatter string) (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.balances[key(ch, chatter)]
	return b, ok
}

func (f *fakeStore) ledgerFor(ch, chatter string) []LedgerEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []LedgerEntry
	for _, e := range f.ledger {
		if e.ChannelTwitchID == ch && e.ChatterTwitchID == chatter {
			out = append(out, e)
		}
	}
	return out
}

// scriptRoller returns its script in order (mod n), then 1s. It counts calls
// so tests can prove "no roll".
type scriptRoller struct {
	mu     sync.Mutex
	script []int
	calls  int
}

func (r *scriptRoller) Intn(n int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	v := 1
	if len(r.script) > 0 {
		v, r.script = r.script[0], r.script[1:]
	}
	return ((v % n) + n) % n
}

func (r *scriptRoller) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

var fixedNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func testService(store Store, r Roller) *nivekSlotsServiceImpl {
	var n atomic.Int64
	return newService(store, r, func() time.Time { return fixedNow }, func() string {
		return fmt.Sprintf("spin%028d", n.Add(1))
	})
}

func TestSpinWin(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	// Outcome roll 0 => win (1-in-20); then symbol index 4 => seven.
	r := &scriptRoller{script: []int{0, 4}}
	svc := testService(store, r)

	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "Alice", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusWin || res.Payout != 200 || res.Bet != 10 || res.NewBalance != 290 {
		t.Fatalf("win result = %+v, want status win, payout 200, bet 10, balance 290 (100-10+200)", res)
	}
	if res.Symbols != [3]string{SymbolSeven, SymbolSeven, SymbolSeven} {
		t.Fatalf("win symbols = %v", res.Symbols)
	}
	if res.UnitName != "coins" || res.DisplayName != "Alice" || res.SpinID == "" || !res.CreatedAt.Equal(fixedNow) {
		t.Fatalf("win metadata = %+v", res)
	}
	if b, _ := store.balance("c1", "u1"); b != 290 {
		t.Fatalf("stored balance = %d", b)
	}

	led := store.ledgerFor("c1", "u1")
	reasons := []string{}
	var sum int64
	for _, e := range led {
		reasons = append(reasons, e.Reason)
		sum += e.Delta
	}
	if fmt.Sprint(reasons) != fmt.Sprint([]string{ReasonStartGrant, ReasonSlotsBet, ReasonSlotsWin}) || sum != 290 {
		t.Fatalf("ledger reasons=%v sum=%d", reasons, sum)
	}
	if led[1].SpinID == nil || *led[1].SpinID != res.SpinID || led[2].SpinID == nil || *led[2].SpinID != res.SpinID {
		t.Fatalf("bet/win ledger rows must carry the spin id: %+v", led)
	}
	if led[0].SpinID != nil {
		t.Fatalf("start grant must not carry a spin id")
	}
}

func TestSpinLose(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	// Outcome roll 7 => lose; reels 0,1,2.
	r := &scriptRoller{script: []int{7, 0, 1, 2}}
	svc := testService(store, r)

	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusLose || res.Payout != 0 || res.NewBalance != 90 {
		t.Fatalf("lose result = %+v", res)
	}
	if res.Symbols != [3]string{SymbolCherry, SymbolLemon, SymbolBell} {
		t.Fatalf("lose symbols = %v", res.Symbols)
	}
	if res.DisplayName != "alice" {
		t.Fatalf("display name should fall back to login, got %q", res.DisplayName)
	}
	if n := len(store.ledgerFor("c1", "u1")); n != 2 {
		t.Fatalf("lose ledger rows = %d, want 2 (grant + bet)", n)
	}
}

func TestReelsShape(t *testing.T) {
	t.Parallel()
	n := len(Symbols)
	for a := range n {
		for b := range n {
			for c := range n {
				for extra := range n - 1 {
					r := &scriptRoller{script: []int{a, b, c, extra}}
					got := reels(r, false)
					if got[0] == got[1] && got[1] == got[2] {
						t.Fatalf("losing reels all identical: %v (script %d,%d,%d,%d)", got, a, b, c, extra)
					}
				}
			}
		}
		r := &scriptRoller{script: []int{a}}
		got := reels(r, true)
		if got[0] != Symbols[a] || got[1] != got[0] || got[2] != got[0] {
			t.Fatalf("winning reels not identical: %v", got)
		}
	}
	// Determinism: same script, same reels.
	r1 := &scriptRoller{script: []int{3, 3, 3, 2}}
	r2 := &scriptRoller{script: []int{3, 3, 3, 2}}
	if reels(r1, false) != reels(r2, false) {
		t.Fatal("reels not deterministic under the same roller script")
	}
}

func TestCryptoRollerRange(t *testing.T) {
	t.Parallel()
	var r CryptoRoller
	seen := map[int]bool{}
	for range 2000 {
		v := r.Intn(6)
		if v < 0 || v >= 6 {
			t.Fatalf("Intn(6) = %d", v)
		}
		seen[v] = true
	}
	if len(seen) != 6 {
		t.Fatalf("2000 draws covered only %v", seen)
	}
	if r.Intn(1) != 0 || r.Intn(0) != 0 {
		t.Fatal("Intn(<=1) must be 0")
	}
	if id := NewSpinID(); len(id) != 32 || len("slots:"+id) > 64 {
		t.Fatalf("spin id %q", id)
	}
	if NewSpinID() == NewSpinID() {
		t.Fatal("spin ids repeat")
	}
}

func TestSpinInsufficientFundsNoDebitNoRoll(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 9
	r := &scriptRoller{script: []int{0}}
	svc := testService(store, r)

	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "Alice", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusInsufficientFunds || res.NewBalance != 9 || res.SpinID != "" || res.Payout != 0 || res.IsSpin() {
		t.Fatalf("insufficient result = %+v", res)
	}
	if r.count() != 0 {
		t.Fatalf("insufficient funds rolled %d times; want no roll", r.count())
	}
	if b, _ := store.balance("c1", "u1"); b != 9 {
		t.Fatalf("balance changed to %d", b)
	}
	if n := len(store.ledgerFor("c1", "u1")); n != 0 {
		t.Fatalf("ledger rows = %d, want 0", n)
	}
}

func TestLazyGrantExactlyOnce(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	for range 3 {
		b, err := svc.Balance(ctx, "c1", "u1", "alice")
		if err != nil {
			t.Fatal(err)
		}
		if b.Balance != 100 || b.UnitName != "coins" {
			t.Fatalf("balance = %+v", b)
		}
	}
	if _, err := svc.Spin(ctx, "c1", "u1", "alice", "", 0); err != nil {
		t.Fatal(err)
	}
	grants := 0
	for _, e := range store.ledgerFor("c1", "u1") {
		if e.Reason == ReasonStartGrant {
			grants++
		}
	}
	if grants != 1 {
		t.Fatalf("start grants = %d, want 1", grants)
	}
}

func TestPerChannelIsolation(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.settings["c2"] = Settings{UnitName: "beans", StartBalance: 50, SlotsBet: 5, SlotsOdds: 2, SlotsPayout: 7, SlotsEnabled: true}
	// c1 spin loses; c2 spin wins (roll 0).
	r := &scriptRoller{script: []int{5, 0, 1, 2, 0, 3}}
	svc := testService(store, r)
	ctx := context.Background()

	r1, err := svc.Spin(ctx, "c1", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := svc.Spin(ctx, "c2", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Status != StatusLose || r1.NewBalance != 90 || r1.UnitName != "coins" {
		t.Fatalf("c1 = %+v", r1)
	}
	if r2.Status != StatusWin || r2.Bet != 5 || r2.Payout != 7 || r2.NewBalance != 52 || r2.UnitName != "beans" {
		t.Fatalf("c2 = %+v, want 50-5+7=52 beans", r2)
	}
	b1, _ := svc.Balance(ctx, "c1", "u1", "alice")
	b2, _ := svc.Balance(ctx, "c2", "u1", "alice")
	if b1.Balance != 90 || b2.Balance != 52 {
		t.Fatalf("balances leaked across channels: c1=%d c2=%d", b1.Balance, b2.Balance)
	}
}

func TestSpinDisabled(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.settings["c1"] = Settings{UnitName: "coins", StartBalance: 100, SlotsBet: 10, SlotsOdds: 20, SlotsPayout: 200, SlotsEnabled: false}
	r := &scriptRoller{}
	svc := testService(store, r)

	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusDisabled || res.IsSpin() || res.SpinID != "" {
		t.Fatalf("disabled result = %+v", res)
	}
	if r.count() != 0 {
		t.Fatal("disabled machine rolled")
	}
	if _, ok := store.balance("c1", "u1"); ok {
		t.Fatal("disabled machine created a balance row")
	}
}

func TestSpinRollsBackOnLedgerError(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 50
	store.txErr = errors.New("boom")
	svc := testService(store, &scriptRoller{script: []int{0}})

	if _, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 0); err == nil {
		t.Fatal("expected error")
	}
	if b, _ := store.balance("c1", "u1"); b != 50 {
		t.Fatalf("balance after failed tx = %d, want 50 (rolled back)", b)
	}
}

func TestResolveSettings(t *testing.T) {
	t.Parallel()
	if got := ResolveSettings(Settings{}, false); got != DefaultSettings() {
		t.Fatalf("no row = %+v", got)
	}
	want := DefaultSettings()
	if want.UnitName != "coins" || want.StartBalance != 100 || want.SlotsBet != 10 || want.SlotsOdds != 20 || want.SlotsPayout != 200 || !want.SlotsEnabled {
		t.Fatalf("defaults drifted: %+v", want)
	}

	cases := []struct {
		name string
		in   Settings
		want Settings
	}{
		{"valid row kept", Settings{"beans", 5, 1, 2, 0, true}, Settings{"beans", 5, 1, 2, 0, true}},
		{"zero bet -> default", Settings{"x", 1, 0, 5, 1, true}, Settings{"x", 1, DefaultBet, 5, 1, true}},
		{"negative bet -> default", Settings{"x", 1, -3, 5, 1, true}, Settings{"x", 1, DefaultBet, 5, 1, true}},
		{"odds 1 -> default", Settings{"x", 1, 1, 1, 1, true}, Settings{"x", 1, 1, DefaultOdds, 1, true}},
		{"negative start/payout -> 0", Settings{"x", -1, 1, 3, -9, false}, Settings{"x", 0, 1, 3, 0, false}},
		{"blank unit -> default", Settings{"  \n ", 1, 1, 3, 1, true}, Settings{DefaultUnitName, 1, 1, 3, 1, true}},
		{"huge amounts capped", Settings{"x", MaxAmount + 1, MaxAmount + 1, 3, MaxAmount + 1, true}, Settings{"x", MaxAmount, MaxAmount, 3, MaxAmount, true}},
		{"long unit capped", Settings{"abcdefghijklmnopqrstuvwxyzabcdefghij", 1, 1, 3, 1, true}, Settings{"abcdefghijklmnopqrstuvwxyzabcdef", 1, 1, 3, 1, true}},
		// Hand-edited rows: the same bounds a dashboard save enforces.
		{"odds above max capped", Settings{"x", 1, 1, MaxOdds + 1, 1, true}, Settings{"x", 1, 1, MaxOdds, 1, true}},
		{"odds at max kept", Settings{"x", 1, 1, MaxOdds, 1, true}, Settings{"x", 1, 1, MaxOdds, 1, true}},
		{"control chars in unit cleaned", Settings{"be\x00an\ts\x7f", 1, 1, 3, 1, true}, Settings{"be an s", 1, 1, 3, 1, true}},
		{"only control chars -> default", Settings{"\x01\x02", 1, 1, 3, 1, true}, Settings{DefaultUnitName, 1, 1, 3, 1, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveSettings(tc.in, true); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSpinUsesClampedSettings(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	// A row that slipped past the DB CHECKs (bet 0, odds 1) must not give free
	// or guaranteed spins.
	store.settings["c1"] = Settings{UnitName: "", StartBalance: 100, SlotsBet: 0, SlotsOdds: 1, SlotsPayout: 200, SlotsEnabled: true}
	svc := testService(store, &scriptRoller{script: []int{3, 0, 1, 2}})
	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bet != DefaultBet || res.Status != StatusLose || res.NewBalance != 90 || res.UnitName != DefaultUnitName {
		t.Fatalf("clamped spin = %+v", res)
	}
}

func TestConcurrentSpinsNeverNegative(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, CryptoRoller{})
	ctx := context.Background()

	var wg sync.WaitGroup
	var spins, broke atomic.Int64
	for range 64 {
		wg.Go(func() {
			for range 10 {
				res, err := svc.Spin(ctx, "c1", "u1", "alice", "", 0)
				if err != nil {
					t.Error(err)
					return
				}
				switch res.Status {
				case StatusWin, StatusLose:
					spins.Add(1)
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
	if final < 0 {
		t.Fatalf("final balance %d", final)
	}
	var sum int64
	for _, e := range store.ledgerFor("c1", "u1") {
		sum += e.Delta
	}
	if sum != final {
		t.Fatalf("ledger sum %d != final balance %d", sum, final)
	}
	if spins.Load()+broke.Load() != 640 || spins.Load() < 10 {
		t.Fatalf("spins=%d broke=%d", spins.Load(), broke.Load())
	}
}

func TestValidateRequests(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return fmt.Sprintf("%0*d", n, 0) }
	ok := SpinRequest{ChannelTwitchID: "1", ChatterTwitchID: "2", ChatterLogin: "a"}
	if err := ValidateSpinRequest(ok); err != nil {
		t.Fatal(err)
	}
	bad := []SpinRequest{
		{ChatterTwitchID: "2", ChatterLogin: "a"},
		{ChannelTwitchID: "1", ChatterLogin: "a"},
		{ChannelTwitchID: "1", ChatterTwitchID: "2"},
		{ChannelTwitchID: long(65), ChatterTwitchID: "2", ChatterLogin: "a"},
		{ChannelTwitchID: "1", ChatterTwitchID: long(65), ChatterLogin: "a"},
		{ChannelTwitchID: "1", ChatterTwitchID: "2", ChatterLogin: long(51)},
		{ChannelTwitchID: "1", ChatterTwitchID: "2", ChatterLogin: "a", ChatterDisplayName: long(101)},
	}
	for i, r := range bad {
		if err := ValidateSpinRequest(r); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("case %d: err = %v, want ErrInvalidRequest", i, err)
		}
	}
	if err := ValidateBalanceRequest(BalanceRequest{ChannelTwitchID: "1", ChatterTwitchID: "2"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("balance without login: %v", err)
	}
	if err := ValidateRefillRequest(RefillRequest{ChannelTwitchID: "1", ChatterTwitchID: "2"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("refill without login: %v", err)
	}
	if err := ValidateRefillRequest(RefillRequest{ChannelTwitchID: "1", ChatterTwitchID: "2", ChatterLogin: "a"}); err != nil {
		t.Errorf("valid refill: %v", err)
	}
}

func i64(v int64) *int64 { return &v }

func TestValidateSpinBet(t *testing.T) {
	t.Parallel()
	base := SpinRequest{ChannelTwitchID: "1", ChatterTwitchID: "2", ChatterLogin: "a"}
	for _, bet := range []*int64{nil, i64(1), i64(10), i64(MaxAmount)} {
		r := base
		r.Bet = bet
		if err := ValidateSpinRequest(r); err != nil {
			t.Errorf("bet %v: %v", bet, err)
		}
	}
	for _, bet := range []int64{0, -1, -50, MaxAmount + 1, math.MaxInt64, math.MinInt64} {
		r := base
		r.Bet = i64(bet)
		if err := ValidateSpinRequest(r); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("bet %d: err = %v, want ErrInvalidRequest", bet, err)
		}
	}
}

func TestSpinCustomBetWinPays20x(t *testing.T) {
	t.Parallel()
	for _, bet := range []int64{1, 7, 50, 100} {
		t.Run(fmt.Sprint(bet), func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			// Outcome roll 0 => win (1-in-20); then symbol 2 => bell.
			svc := testService(store, &scriptRoller{script: []int{0, 2}})

			res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", bet)
			if err != nil {
				t.Fatal(err)
			}
			wantBal := 100 - bet + 20*bet
			if res.Status != StatusWin || res.Bet != bet || res.Payout != 20*bet || res.NewBalance != wantBal {
				t.Fatalf("bet %d: %+v, want win, payout %d, balance %d", bet, res, 20*bet, wantBal)
			}
			if res.DefaultBet != DefaultBet || res.RefillAmount != DefaultRefill {
				t.Fatalf("bet %d: default bet/refill = %d/%d", bet, res.DefaultBet, res.RefillAmount)
			}
			led := store.ledgerFor("c1", "u1")
			if len(led) != 3 || led[1].Delta != -bet || led[2].Delta != 20*bet {
				t.Fatalf("bet %d: ledger = %+v", bet, led)
			}
		})
	}
}

func TestSpinCustomBetLoseDebitsBet(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, &scriptRoller{script: []int{5, 0, 1, 2}})
	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 7)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusLose || res.Bet != 7 || res.Payout != 0 || res.NewBalance != 93 {
		t.Fatalf("lose = %+v, want bet 7, balance 93", res)
	}
}

func TestSpinOmittedBetUsesChannelDefault(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.settings["c1"] = Settings{UnitName: "beans", StartBalance: 100, SlotsBet: 4, SlotsOdds: 20, SlotsPayout: 80, SlotsEnabled: true}
	svc := testService(store, &scriptRoller{script: []int{5, 0, 1, 2}})
	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bet != 4 || res.DefaultBet != 4 || res.NewBalance != 96 || res.UnitName != "beans" {
		t.Fatalf("default-bet spin = %+v, want bet 4 from settings", res)
	}
}

func TestSpinBetEqualToBalanceAllowed(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 4
	svc := testService(store, &scriptRoller{script: []int{5, 0, 1, 2}})
	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusLose || res.NewBalance != 0 {
		t.Fatalf("all-in = %+v, want lose to 0", res)
	}
}

func TestSpinCustomBetOverBalanceInsufficient(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 5
	r := &scriptRoller{script: []int{0}}
	svc := testService(store, r)

	res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", 6)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusInsufficientFunds || res.Bet != 6 || res.NewBalance != 5 || res.IsSpin() || res.SpinID != "" {
		t.Fatalf("over-balance = %+v, want insufficient with bet 6 and balance 5", res)
	}
	if r.count() != 0 {
		t.Fatalf("rolled %d times; want none", r.count())
	}
	if b, _ := store.balance("c1", "u1"); b != 5 || len(store.ledgerFor("c1", "u1")) != 0 {
		t.Fatalf("balance %d / ledger changed", b)
	}
}

func TestSpinZeroBalanceInsufficient(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 0
	svc := testService(store, &scriptRoller{})
	for _, bet := range []int64{0, 1} {
		res, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", bet)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusInsufficientFunds || res.NewBalance != 0 || res.DefaultBet != DefaultBet || res.RefillAmount != DefaultRefill {
			t.Fatalf("bet %d at 0 = %+v", bet, res)
		}
	}
}

func TestSpinRejectsOutOfRangeBet(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	r := &scriptRoller{}
	svc := testService(store, r)
	for _, bet := range []int64{-1, -100, MaxAmount + 1} {
		if _, err := svc.Spin(context.Background(), "c1", "u1", "alice", "", bet); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("bet %d: err = %v, want ErrInvalidRequest", bet, err)
		}
	}
	if _, ok := store.balance("c1", "u1"); ok || r.count() != 0 {
		t.Fatal("rejected bet touched the store or rolled")
	}
}

func TestWinPayout(t *testing.T) {
	t.Parallel()
	def := DefaultSettings()
	cases := []struct {
		bet  int64
		s    Settings
		want int64
	}{
		{10, def, 200},
		{7, def, 140},
		{50, def, 1000},
		{1, def, 20},
		{MaxAmount, def, 20 * MaxAmount},
		// Non-integer ratio: the default bet still pays exactly SlotsPayout.
		{5, Settings{SlotsBet: 5, SlotsPayout: 7}, 7},
		{10, Settings{SlotsBet: 5, SlotsPayout: 7}, 14},
		{3, Settings{SlotsBet: 5, SlotsPayout: 7}, 4},
		{10, Settings{SlotsBet: 10, SlotsPayout: 0}, 0},
		// 128-bit product: no overflow; saturates instead of wrapping.
		{MaxAmount, Settings{SlotsBet: 1, SlotsPayout: MaxAmount}, math.MaxInt64},
		{0, def, 0},
	}
	for _, tc := range cases {
		if got := WinPayout(tc.bet, tc.s); got != tc.want {
			t.Errorf("WinPayout(%d, bet %d / payout %d) = %d, want %d", tc.bet, tc.s.SlotsBet, tc.s.SlotsPayout, got, tc.want)
		}
	}
}

func TestRefillAtZero(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 0
	svc := testService(store, &scriptRoller{})

	res, err := svc.Refill(context.Background(), "c1", "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRefilled || res.Balance != 1000 || res.Amount != 1000 || res.UnitName != "coins" {
		t.Fatalf("refill = %+v, want refilled with 1000", res)
	}
	if b, _ := store.balance("c1", "u1"); b != 1000 {
		t.Fatalf("stored balance = %d, want 1000", b)
	}
	led := store.ledgerFor("c1", "u1")
	if len(led) != 1 || led[0].Reason != ReasonSlotsRefill || led[0].Delta != 1000 || led[0].BalanceAfter != 1000 || led[0].SpinID != nil {
		t.Fatalf("ledger = %+v, want one slots_refill +1000 row", led)
	}
}

// TestRefillDoesNotChangeSlotsDefaults pins the amounts a !refill must not
// move: only the refill is 1000; start balance, bet, odds and payout stay.
func TestRefillDoesNotChangeSlotsDefaults(t *testing.T) {
	t.Parallel()
	if DefaultRefill != 1000 || DefaultStartBalance != 100 || DefaultBet != 10 || DefaultOdds != 20 || DefaultPayout != 200 {
		t.Fatalf("defaults refill/start/bet/odds/payout = %d/%d/%d/%d/%d, want 1000/100/10/20/200",
			DefaultRefill, DefaultStartBalance, DefaultBet, DefaultOdds, DefaultPayout)
	}
}

// TestSpinAfterRefillUsesSameBetAndOdds: after a refill to 1000, a plain spin
// still costs 10, still wins on roll 0 of 1-in-20 and pays 200, and still
// loses on any other roll.
func TestSpinAfterRefillUsesSameBetAndOdds(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.balances[key("c1", "u1")] = 0
	// Roll 0 of 20 => win (reel 4); roll 19 of 20 => lose (reels 0,1,2).
	r := &rangeRecorder{inner: &scriptRoller{script: []int{0, 4, 19, 0, 1, 2}}}
	svc := testService(store, r)
	ctx := context.Background()

	if res, err := svc.Refill(ctx, "c1", "u1", "alice"); err != nil || res.Status != StatusRefilled || res.Balance != 1000 {
		t.Fatalf("refill = %+v, %v", res, err)
	}
	win, err := svc.Spin(ctx, "c1", "u1", "alice", "", 0)
	if err != nil || win.Status != StatusWin || win.Bet != 10 || win.Payout != 200 || win.NewBalance != 1190 {
		t.Fatalf("win after refill = %+v, %v, want bet 10, payout 200, balance 1190", win, err)
	}
	if win.DefaultBet != 10 || win.RefillAmount != 1000 {
		t.Fatalf("win default bet/refill = %d/%d, want 10/1000", win.DefaultBet, win.RefillAmount)
	}
	lose, err := svc.Spin(ctx, "c1", "u1", "alice", "", 0)
	if err != nil || lose.Status != StatusLose || lose.Bet != 10 || lose.Payout != 0 || lose.NewBalance != 1180 {
		t.Fatalf("lose after refill = %+v, %v, want bet 10, balance 1180", lose, err)
	}
	// Each spin rolls the outcome first (1-in-N): a win then rolls one symbol,
	// a loss three reels.
	if len(r.ns) != 6 || r.ns[0] != DefaultOdds || r.ns[2] != DefaultOdds {
		t.Fatalf("roll ranges = %v, want the outcome rolled 1-in-%d on both spins", r.ns, DefaultOdds)
	}
}

// rangeRecorder records the n of every Intn call and delegates the result.
type rangeRecorder struct {
	inner Roller
	ns    []int
}

func (r *rangeRecorder) Intn(n int) int {
	r.ns = append(r.ns, n)
	return r.inner.Intn(n)
}

// TestRefillFirstUseIsNotAStartGrant: a chatter with no balance row counts as
// 0. The first !refill creates the row at 1000 with the refill reason, not the
// start grant (which would leave 100 and then refuse).
func TestRefillFirstUseIsNotAStartGrant(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	svc := testService(store, &scriptRoller{})

	res, err := svc.Refill(context.Background(), "c1", "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRefilled || res.Balance != 1000 {
		t.Fatalf("first refill = %+v, want refilled to 1000", res)
	}
	led := store.ledgerFor("c1", "u1")
	if len(led) != 1 || led[0].Reason != ReasonSlotsRefill {
		t.Fatalf("ledger = %+v, want exactly one slots_refill row (no start_grant)", led)
	}
	// The row now exists, so a later !balance does not grant again.
	b, err := svc.Balance(context.Background(), "c1", "u1", "alice")
	if err != nil || b.Balance != 1000 || len(store.ledgerFor("c1", "u1")) != 1 {
		t.Fatalf("balance after refill = %+v, %v", b, err)
	}
}

func TestRefillAboveZeroRefuses(t *testing.T) {
	t.Parallel()
	for _, bal := range []int64{1, 9, 100, 999, 1000, 5000} {
		store := newFakeStore()
		store.balances[key("c1", "u1")] = bal
		svc := testService(store, &scriptRoller{})
		res, err := svc.Refill(context.Background(), "c1", "u1", "alice")
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusNotEmpty || res.Balance != bal || res.Amount != 0 {
			t.Fatalf("balance %d: refill = %+v, want not_empty with the current balance", bal, res)
		}
		if b, _ := store.balance("c1", "u1"); b != bal || len(store.ledgerFor("c1", "u1")) != 0 {
			t.Fatalf("balance %d: credited or wrote the ledger (now %d)", bal, b)
		}
	}
}

func TestRefillDisabled(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.settings["c1"] = Settings{UnitName: "beans", StartBalance: 100, SlotsBet: 10, SlotsOdds: 20, SlotsPayout: 200, SlotsEnabled: false}
	svc := testService(store, &scriptRoller{})
	res, err := svc.Refill(context.Background(), "c1", "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusDisabled || res.Amount != 0 {
		t.Fatalf("disabled refill = %+v", res)
	}
	if _, ok := store.balance("c1", "u1"); ok {
		t.Fatal("disabled refill created a balance row")
	}
}

func TestRefillRollsBackOnLedgerError(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	store.txErr = errors.New("boom")
	svc := testService(store, &scriptRoller{})
	if _, err := svc.Refill(context.Background(), "c1", "u1", "alice"); err == nil {
		t.Fatal("expected error")
	}
	if _, ok := store.balance("c1", "u1"); ok {
		t.Fatal("failed refill left a balance row behind")
	}
}

func TestConcurrentRefillsCreditOnce(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"no row", "row at 0"} {
		t.Run(start, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			if start == "row at 0" {
				store.balances[key("c1", "u1")] = 0
			}
			svc := testService(store, &scriptRoller{})

			var wg sync.WaitGroup
			var refilled, refused atomic.Int64
			for range 32 {
				wg.Go(func() {
					res, err := svc.Refill(context.Background(), "c1", "u1", "alice")
					if err != nil {
						t.Error(err)
						return
					}
					switch res.Status {
					case StatusRefilled:
						refilled.Add(1)
					case StatusNotEmpty:
						refused.Add(1)
						if res.Balance != 1000 {
							t.Errorf("refused refill saw balance %d, want 1000", res.Balance)
						}
					}
				})
			}
			wg.Wait()
			if refilled.Load() != 1 || refused.Load() != 31 {
				t.Fatalf("refilled=%d refused=%d, want exactly one credit", refilled.Load(), refused.Load())
			}
			if b, _ := store.balance("c1", "u1"); b != 1000 {
				t.Fatalf("final balance %d, want 1000", b)
			}
			if led := store.ledgerFor("c1", "u1"); len(led) != 1 || led[0].Reason != ReasonSlotsRefill {
				t.Fatalf("ledger = %+v", led)
			}
		})
	}
}
