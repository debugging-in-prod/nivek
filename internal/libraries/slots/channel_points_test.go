package slots

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/lib/pq"
)

// Fake-store support for the channel-points credit. Kept in this file so the
// shared fake in service_test.go only gains one field.

func (f *fakeStore) LoadChannelPointsSettings(_ context.Context, ch string) (ChannelPointsSettings, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.channelPoints[ch]
	return s, ok, nil
}

func (f *fakeStore) ChannelPointsRewards(context.Context) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for ch, s := range f.channelPoints {
		if strings.TrimSpace(s.RewardID) != "" {
			out[ch] = s.RewardID
		}
	}
	return out, nil
}

func (f *fakeStore) setChannelPoints(ch, rewardID string, perCoin int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.channelPoints == nil {
		f.channelPoints = map[string]ChannelPointsSettings{}
	}
	f.channelPoints[ch] = ChannelPointsSettings{RewardID: rewardID, PointsPerCoin: perCoin}
}

// AppendRedemptionLedger enforces the same uniqueness as the partial unique
// index channel_currency_ledger_redemption_uniq: one row per (channel,
// redemption id) among rows that carry one. Uniqueness is derived from the
// ledger itself, so InTx's rollback (ledger truncation) undoes it too.
func (t fakeTx) AppendRedemptionLedger(e LedgerEntry) (bool, error) {
	if t.f.txErr != nil {
		err := t.f.txErr
		t.f.txErr = nil
		return false, err
	}
	if e.RedemptionID == nil || *e.RedemptionID == "" {
		return false, errors.New("empty redemption id")
	}
	for _, old := range t.f.ledger {
		if old.RedemptionID != nil && old.ChannelTwitchID == e.ChannelTwitchID && *old.RedemptionID == *e.RedemptionID {
			return false, nil
		}
	}
	t.f.ledger = append(t.f.ledger, e)
	return true, nil
}

// cpErrStore fails LoadChannelPointsSettings, e.g. a DB outage.
type cpErrStore struct {
	*fakeStore
	err error
}

func (s cpErrStore) LoadChannelPointsSettings(context.Context, string) (ChannelPointsSettings, bool, error) {
	return ChannelPointsSettings{}, false, s.err
}

const (
	cpChannel = "chan1"
	cpChatter = "viewer1"
	cpReward  = "reward-coins"
)

func redemption(id string, cost int64) RedemptionCredit {
	return RedemptionCredit{
		ChannelTwitchID: cpChannel,
		ChatterTwitchID: cpChatter,
		ChatterLogin:    "viewer",
		RedemptionID:    id,
		RewardID:        cpReward,
		RewardCost:      cost,
		Status:          RedemptionStatusUnfulfilled,
	}
}

func assertLedgerSums(t *testing.T, store *fakeStore, ch, chatter string) {
	t.Helper()
	bal, ok := store.balance(ch, chatter)
	if !ok {
		t.Fatalf("no balance row for %s/%s", ch, chatter)
	}
	var sum int64
	for _, e := range store.ledgerFor(ch, chatter) {
		sum += e.Delta
	}
	if sum != bal {
		t.Fatalf("ledger sums to %d, balance is %d", sum, bal)
	}
}

func redemptionRows(store *fakeStore, ch, chatter string) []LedgerEntry {
	var out []LedgerEntry
	for _, e := range store.ledgerFor(ch, chatter) {
		if e.Reason == ReasonChannelPointsRedemption {
			out = append(out, e)
		}
	}
	return out
}

func TestChannelPointsCoins(t *testing.T) {
	cases := []struct {
		cost, rate, coins, rem int64
	}{
		{100, 100, 1, 0},
		{250, 100, 2, 50},
		{99, 100, 0, 99},
		{10000, 100, 100, 0},
		{500, 50, 10, 0},
		{1, 1, 1, 0},
		{0, 100, 0, 0},
		{-5, 100, 0, 0},
		{100, 0, 0, 0},
		{math.MaxInt64, 1, MaxAmount, 0},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%d/%d", c.cost, c.rate), func(t *testing.T) {
			coins, rem := ChannelPointsCoins(c.cost, c.rate)
			if coins != c.coins || rem != c.rem {
				t.Fatalf("ChannelPointsCoins(%d, %d) = %d, %d; want %d, %d", c.cost, c.rate, coins, rem, c.coins, c.rem)
			}
		})
	}
}

func TestResolveChannelPointsSettings(t *testing.T) {
	cases := []struct {
		name  string
		row   ChannelPointsSettings
		found bool
		want  ChannelPointsSettings
	}{
		{"no row is off", ChannelPointsSettings{RewardID: "x", PointsPerCoin: 5}, false, ChannelPointsSettings{PointsPerCoin: DefaultChannelPointsPerCoin}},
		{"blank reward is off", ChannelPointsSettings{RewardID: "  ", PointsPerCoin: 100}, true, ChannelPointsSettings{PointsPerCoin: 100}},
		{"trimmed", ChannelPointsSettings{RewardID: " r1 ", PointsPerCoin: 50}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: 50}},
		{"zero rate defaults", ChannelPointsSettings{RewardID: "r1", PointsPerCoin: 0}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: DefaultChannelPointsPerCoin}},
		{"negative rate defaults", ChannelPointsSettings{RewardID: "r1", PointsPerCoin: -3}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: DefaultChannelPointsPerCoin}},
		{"huge rate capped", ChannelPointsSettings{RewardID: "r1", PointsPerCoin: math.MaxInt64}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: MaxChannelPointsPerCoin}},
		{"rate just over the save bound capped", ChannelPointsSettings{RewardID: "r1", PointsPerCoin: MaxChannelPointsPerCoin + 1}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: MaxChannelPointsPerCoin}},
		{"rate at the save bound kept", ChannelPointsSettings{RewardID: "r1", PointsPerCoin: MaxChannelPointsPerCoin}, true, ChannelPointsSettings{RewardID: "r1", PointsPerCoin: MaxChannelPointsPerCoin}},
		{"reward with a space is off", ChannelPointsSettings{RewardID: "r 1", PointsPerCoin: 100}, true, ChannelPointsSettings{PointsPerCoin: 100}},
		{"reward with punctuation is off", ChannelPointsSettings{RewardID: "r1;drop", PointsPerCoin: 100}, true, ChannelPointsSettings{PointsPerCoin: 100}},
		{"overlong reward is off", ChannelPointsSettings{RewardID: strings.Repeat("a", MaxRewardIDLen+1), PointsPerCoin: 100}, true, ChannelPointsSettings{PointsPerCoin: 100}},
		{"reward at max length kept", ChannelPointsSettings{RewardID: strings.Repeat("a", MaxRewardIDLen), PointsPerCoin: 100}, true, ChannelPointsSettings{RewardID: strings.Repeat("a", MaxRewardIDLen), PointsPerCoin: 100}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ResolveChannelPointsSettings(c.row, c.found); got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestCreditRedemptionOptInOff(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeStore)
	}{
		{"no settings row", func(*fakeStore) {}},
		{"settings row without channel points", func(f *fakeStore) {
			f.settings[cpChannel] = DefaultSettings()
		}},
		{"empty reward id", func(f *fakeStore) { f.setChannelPoints(cpChannel, "", 100) }},
		{"blank reward id", func(f *fakeStore) { f.setChannelPoints(cpChannel, "   ", 100) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			c.setup(store)
			svc := testService(store, &scriptRoller{})
			res, err := svc.CreditRedemption(context.Background(), redemption("red-1", 100))
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != StatusRedemptionNotConfigured || res.Coins != 0 {
				t.Fatalf("result = %+v", res)
			}
			if _, ok := store.balance(cpChannel, cpChatter); ok {
				t.Fatal("opt-in off created a balance row")
			}
			if len(store.ledger) != 0 {
				t.Fatalf("opt-in off wrote ledger rows: %+v", store.ledger)
			}
		})
	}
}

// A reward id hand-edited into a malformed value can never match a Twitch
// reward id (a UUID), so it is treated as off, never as a match.
func TestCreditRedemptionMalformedStoredRewardIsOff(t *testing.T) {
	for _, stored := range []string{"reward coins", "reward-coins;", strings.Repeat("r", MaxRewardIDLen+1)} {
		store := newFakeStore()
		store.setChannelPoints(cpChannel, stored, 100)
		svc := testService(store, &scriptRoller{})
		r := redemption("red-1", 100)
		r.RewardID = stored
		res, err := svc.CreditRedemption(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusRedemptionNotConfigured || len(store.ledger) != 0 {
			t.Fatalf("stored %q: result = %+v ledger = %d", stored, res, len(store.ledger))
		}
	}
}

func TestRewardConfigured(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints("on", cpReward, 100)
	store.setChannelPoints("blank", "  ", 100)
	store.setChannelPoints("bad", "not a uuid", 100)
	svc := testService(store, &scriptRoller{})
	for ch, want := range map[string]bool{"on": true, "blank": false, "bad": false, "missing": false, " ": false} {
		got, err := svc.RewardConfigured(context.Background(), ch)
		if err != nil || got != want {
			t.Fatalf("RewardConfigured(%q) = %v, %v; want %v", ch, got, err, want)
		}
	}

	errSvc := testService(cpErrStore{fakeStore: store, err: ErrSchemaNotMigrated}, &scriptRoller{})
	if _, err := errSvc.RewardConfigured(context.Background(), "on"); !errors.Is(err, ErrSchemaNotMigrated) {
		t.Fatalf("store error = %v", err)
	}
}

func TestRewardChannels(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints("c3", "reward-3", 100)
	store.setChannelPoints("c1", "reward-1", 50)
	store.setChannelPoints("off", "", 100)
	store.setChannelPoints("blank", "   ", 100)
	store.setChannelPoints("bad", "bad id!", 100)
	got, err := testService(store, &scriptRoller{}).RewardChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[c1 c3]" {
		t.Fatalf("RewardChannels = %v, want [c1 c3]", got)
	}
}

func TestCreditRedemptionWrongReward(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})

	r := redemption("red-1", 1000)
	r.RewardID = "some-other-reward"
	res, err := svc.CreditRedemption(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRedemptionOtherReward {
		t.Fatalf("result = %+v", res)
	}
	// Exact match only: case or whitespace differences are another reward.
	for _, id := range []string{"REWARD-COINS", " reward-coins"} {
		r.RewardID = id
		if res, _ := svc.CreditRedemption(context.Background(), r); res.Status != StatusRedemptionOtherReward {
			t.Fatalf("reward %q: result = %+v", id, res)
		}
	}
	if _, ok := store.balance(cpChannel, cpChatter); ok || len(store.ledger) != 0 {
		t.Fatal("non-matching reward touched the store")
	}
}

func TestCreditRedemptionConversion(t *testing.T) {
	cases := []struct {
		name      string
		rate      int64
		cost      int64
		wantCoins int64
		wantRem   int64
	}{
		{"100 -> 1", 100, 100, 1, 0},
		{"250 -> 2", 100, 250, 2, 50},
		{"10000 -> 100", 100, 10000, 100, 0},
		{"custom rate 50: 500 -> 10", 50, 500, 10, 0},
		{"custom rate 1: 7 -> 7", 1, 7, 7, 0},
		{"custom rate 1000: 2500 -> 2", 1000, 2500, 2, 500},
		{"stored rate 0 uses default", 0, 300, 3, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			store.setChannelPoints(cpChannel, cpReward, c.rate)
			svc := testService(store, &scriptRoller{})

			res, err := svc.CreditRedemption(context.Background(), redemption("red-1", c.cost))
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != StatusRedemptionCredited || res.Coins != c.wantCoins || res.Remainder != c.wantRem {
				t.Fatalf("result = %+v; want %d coins, remainder %d", res, c.wantCoins, c.wantRem)
			}
			want := DefaultStartBalance + c.wantCoins
			if res.Balance != want || res.UnitName != DefaultUnitName {
				t.Fatalf("result = %+v; want balance %d", res, want)
			}
			if bal, _ := store.balance(cpChannel, cpChatter); bal != want {
				t.Fatalf("stored balance = %d, want %d", bal, want)
			}
			rows := redemptionRows(store, cpChannel, cpChatter)
			if len(rows) != 1 || rows[0].Delta != c.wantCoins || rows[0].BalanceAfter != want ||
				rows[0].RedemptionID == nil || *rows[0].RedemptionID != "red-1" || rows[0].SpinID != nil {
				t.Fatalf("redemption ledger rows = %+v", rows)
			}
			assertLedgerSums(t, store, cpChannel, cpChatter)
		})
	}
}

func TestCreditRedemptionBelowRate(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})

	res, err := svc.CreditRedemption(context.Background(), redemption("red-1", 99))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRedemptionBelowRate || res.Coins != 0 || res.PointsPerCoin != 100 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := store.balance(cpChannel, cpChatter); ok || len(store.ledger) != 0 {
		t.Fatal("below-rate redemption touched the store")
	}
}

func TestCreditRedemptionIgnoredInputs(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*RedemptionCredit)
	}{
		{"canceled", func(r *RedemptionCredit) { r.Status = "canceled" }},
		{"unknown status", func(r *RedemptionCredit) { r.Status = "pending" }},
		{"empty status", func(r *RedemptionCredit) { r.Status = "" }},
		{"empty user id", func(r *RedemptionCredit) { r.ChatterTwitchID = "" }},
		{"blank user id", func(r *RedemptionCredit) { r.ChatterTwitchID = "  " }},
		{"empty channel", func(r *RedemptionCredit) { r.ChannelTwitchID = "" }},
		{"empty reward id", func(r *RedemptionCredit) { r.RewardID = "" }},
		{"empty redemption id", func(r *RedemptionCredit) { r.RedemptionID = "" }},
		{"zero cost", func(r *RedemptionCredit) { r.RewardCost = 0 }},
		{"negative cost", func(r *RedemptionCredit) { r.RewardCost = -100 }},
		{"oversize user id", func(r *RedemptionCredit) { r.ChatterTwitchID = string(make([]byte, MaxIDLen+1)) }},
		{"oversize login", func(r *RedemptionCredit) { r.ChatterLogin = string(make([]byte, MaxLoginLen+1)) }},
		{"oversize redemption id", func(r *RedemptionCredit) { r.RedemptionID = string(make([]byte, maxRedemptionIDLen+1)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			store.setChannelPoints(cpChannel, cpReward, 100)
			svc := testService(store, &scriptRoller{})
			r := redemption("red-1", 500)
			c.mutate(&r)
			res, err := svc.CreditRedemption(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != StatusRedemptionIgnored {
				t.Fatalf("result = %+v", res)
			}
			if len(store.ledger) != 0 || len(store.balances) != 0 {
				t.Fatal("ignored redemption touched the store")
			}
		})
	}
}

func TestCreditRedemptionFulfilledIsCredited(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})
	r := redemption("red-1", 200)
	r.Status = RedemptionStatusFulfilled
	res, err := svc.CreditRedemption(context.Background(), r)
	if err != nil || res.Status != StatusRedemptionCredited || res.Coins != 2 {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestCreditRedemptionReplayCreditsOnce(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	first, err := svc.CreditRedemption(ctx, redemption("red-1", 500))
	if err != nil || first.Status != StatusRedemptionCredited || first.Balance != 105 {
		t.Fatalf("first = %+v, err = %v", first, err)
	}
	second, err := svc.CreditRedemption(ctx, redemption("red-1", 500))
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != StatusRedemptionAlreadyCredited || second.Coins != 0 || second.Balance != 105 {
		t.Fatalf("second = %+v", second)
	}
	if bal, _ := store.balance(cpChannel, cpChatter); bal != 105 {
		t.Fatalf("balance = %d, want 105", bal)
	}
	if rows := redemptionRows(store, cpChannel, cpChatter); len(rows) != 1 {
		t.Fatalf("redemption rows = %d, want 1", len(rows))
	}
	assertLedgerSums(t, store, cpChannel, cpChatter)

	// A different redemption of the same reward is a new purchase.
	third, err := svc.CreditRedemption(ctx, redemption("red-2", 500))
	if err != nil || third.Status != StatusRedemptionCredited || third.Balance != 110 {
		t.Fatalf("third = %+v, err = %v", third, err)
	}
	// Lazy start grant applied exactly once across both credits.
	grants := 0
	for _, e := range store.ledgerFor(cpChannel, cpChatter) {
		if e.Reason == ReasonStartGrant {
			grants++
		}
	}
	if grants != 1 {
		t.Fatalf("start grants = %d, want 1", grants)
	}
	assertLedgerSums(t, store, cpChannel, cpChatter)
}

func TestCreditRedemptionKeyedByChannelAndRedemptionID(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	store.setChannelPoints("chan2", cpReward, 100)
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	if res, err := svc.CreditRedemption(ctx, redemption("red-1", 100)); err != nil || res.Status != StatusRedemptionCredited {
		t.Fatalf("first = %+v, err = %v", res, err)
	}

	// Same channel + redemption id, different chatter: already credited. (The
	// balance row is still ensured first, so that chatter gets only the
	// ordinary start grant.)
	other := redemption("red-1", 100)
	other.ChatterTwitchID = "viewer2"
	res, err := svc.CreditRedemption(ctx, other)
	if err != nil || res.Status != StatusRedemptionAlreadyCredited {
		t.Fatalf("other chatter = %+v, err = %v", res, err)
	}
	if bal, _ := store.balance(cpChannel, "viewer2"); bal != DefaultStartBalance {
		t.Fatalf("viewer2 balance = %d, want start balance only", bal)
	}
	if rows := redemptionRows(store, cpChannel, "viewer2"); len(rows) != 0 {
		t.Fatalf("viewer2 got redemption rows: %+v", rows)
	}

	// Same redemption id in another channel is a different key.
	elsewhere := redemption("red-1", 100)
	elsewhere.ChannelTwitchID = "chan2"
	res, err = svc.CreditRedemption(ctx, elsewhere)
	if err != nil || res.Status != StatusRedemptionCredited || res.Balance != DefaultStartBalance+1 {
		t.Fatalf("other channel = %+v, err = %v", res, err)
	}
}

func TestCreditRedemptionUsesChannelStartBalance(t *testing.T) {
	store := newFakeStore()
	st := DefaultSettings()
	st.StartBalance = 7
	st.UnitName = "beans"
	st.SlotsEnabled = false // slots off does not turn the reward off
	store.settings[cpChannel] = st
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})

	res, err := svc.CreditRedemption(context.Background(), redemption("red-1", 300))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRedemptionCredited || res.Balance != 10 || res.UnitName != "beans" {
		t.Fatalf("result = %+v", res)
	}
	assertLedgerSums(t, store, cpChannel, cpChatter)
}

func TestCreditRedemptionSaturates(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 1)
	store.balances[key(cpChannel, cpChatter)] = math.MaxInt64 - 3
	svc := testService(store, &scriptRoller{})

	res, err := svc.CreditRedemption(context.Background(), redemption("red-1", 1000))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusRedemptionCredited || res.Balance != math.MaxInt64 || res.Coins != 3 {
		t.Fatalf("result = %+v", res)
	}
	rows := redemptionRows(store, cpChannel, cpChatter)
	if len(rows) != 1 || rows[0].Delta != 3 || rows[0].BalanceAfter != math.MaxInt64 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestCreditRedemptionPerChannelIsolation(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	if res, err := svc.CreditRedemption(ctx, redemption("red-1", 400)); err != nil || res.Status != StatusRedemptionCredited {
		t.Fatalf("chan1 = %+v, err = %v", res, err)
	}
	// chan2 has not opted in, even though the reward id is the same string.
	r := redemption("red-9", 400)
	r.ChannelTwitchID = "chan2"
	res, err := svc.CreditRedemption(ctx, r)
	if err != nil || res.Status != StatusRedemptionNotConfigured {
		t.Fatalf("chan2 = %+v, err = %v", res, err)
	}
	if _, ok := store.balance("chan2", cpChatter); ok {
		t.Fatal("chan2 balance row created")
	}
	if bal, _ := store.balance(cpChannel, cpChatter); bal != DefaultStartBalance+4 {
		t.Fatalf("chan1 balance = %d", bal)
	}
}

func TestCreditRedemptionRollsBackOnLedgerError(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})
	ctx := context.Background()

	// Pre-create the row so the only ledger write is the redemption's.
	store.balances[key(cpChannel, cpChatter)] = 50
	store.txErr = errors.New("db down")
	if _, err := svc.CreditRedemption(ctx, redemption("red-1", 200)); err == nil {
		t.Fatal("expected error")
	}
	if bal, _ := store.balance(cpChannel, cpChatter); bal != 50 || len(store.ledger) != 0 {
		t.Fatalf("not rolled back: balance %d, ledger %+v", bal, store.ledger)
	}
	// The retry (Twitch redelivers after a 5xx) pays: the failed attempt left
	// no redemption row behind.
	res, err := svc.CreditRedemption(ctx, redemption("red-1", 200))
	if err != nil || res.Status != StatusRedemptionCredited || res.Balance != 52 {
		t.Fatalf("retry = %+v, err = %v", res, err)
	}
}

func TestCreditRedemptionSettingsError(t *testing.T) {
	store := cpErrStore{fakeStore: newFakeStore(), err: errors.New("db down")}
	svc := testService(store, &scriptRoller{})
	if _, err := svc.CreditRedemption(context.Background(), redemption("red-1", 100)); err == nil {
		t.Fatal("expected error")
	}
	if len(store.ledger) != 0 || len(store.balances) != 0 {
		t.Fatal("settings error touched the store")
	}
}

func TestChannelPointsSettingsErrMarksMissingColumn(t *testing.T) {
	missing := fmt.Errorf("query: %w", &pq.Error{Code: pgUndefinedColumn, Message: `column "channel_points_reward_id" does not exist`})
	if err := channelPointsSettingsErr("chan1", missing); !errors.Is(err, ErrSchemaNotMigrated) {
		t.Fatalf("missing column not marked: %v", err)
	}
	other := &pq.Error{Code: "08006", Message: "connection failure"}
	if err := channelPointsSettingsErr("chan1", other); errors.Is(err, ErrSchemaNotMigrated) || !errors.Is(err, other) {
		t.Fatalf("other error mis-marked: %v", err)
	}
}

func TestCreditRedemptionConcurrentDuplicatesCreditOnce(t *testing.T) {
	store := newFakeStore()
	store.setChannelPoints(cpChannel, cpReward, 100)
	svc := testService(store, &scriptRoller{})

	const n = 16
	var wg sync.WaitGroup
	statuses := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.CreditRedemption(context.Background(), redemption("red-1", 1000))
			statuses[i], errs[i] = res.Status, err
		}()
	}
	wg.Wait()

	credited := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		switch statuses[i] {
		case StatusRedemptionCredited:
			credited++
		case StatusRedemptionAlreadyCredited:
		default:
			t.Fatalf("unexpected status %q", statuses[i])
		}
	}
	if credited != 1 {
		t.Fatalf("credited %d times, want 1", credited)
	}
	if bal, _ := store.balance(cpChannel, cpChatter); bal != DefaultStartBalance+10 {
		t.Fatalf("balance = %d", bal)
	}
	assertLedgerSums(t, store, cpChannel, cpChatter)
}
