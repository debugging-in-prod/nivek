package slots

import (
	"context"
	"errors"
	"testing"
)

func sptr(s string) *string { return &s }
func bptr(b bool) *bool     { return &b }

func validSettingsRequest() ChannelSettingsRequest {
	return ChannelSettingsRequest{
		UnitName: sptr("coins"), StartBalance: i64(100), SlotsBet: i64(10), SlotsOdds: i64(20),
		SlotsPayout: i64(200), SlotsEnabled: bptr(true), ChannelPointsPerCoin: i64(100),
	}
}

// The dashboard defaults must be exactly what a channel with no row gets from
// !slots (DefaultSettings) and the channel points credit
// (ResolveChannelPointsSettings).
func TestDefaultChannelSettingsMatchBotDefaults(t *testing.T) {
	d := DefaultChannelSettings()
	s := ResolveSettings(Settings{}, false)
	cp := ResolveChannelPointsSettings(ChannelPointsSettings{}, false)
	if d.UnitName != s.UnitName || d.StartBalance != s.StartBalance || d.SlotsBet != s.SlotsBet ||
		d.SlotsOdds != s.SlotsOdds || d.SlotsPayout != s.SlotsPayout || d.SlotsEnabled != s.SlotsEnabled {
		t.Fatalf("defaults %+v differ from slots defaults %+v", d, s)
	}
	if d.ChannelPointsRewardID != nil || cp.RewardID != "" || d.ChannelPointsPerCoin != cp.PointsPerCoin {
		t.Fatalf("channel points defaults %+v vs %+v", d, cp)
	}
	// And the literal values documented in init.sql / ROADMAP.md.
	if d.UnitName != "coins" || d.StartBalance != 100 || d.SlotsBet != 10 || d.SlotsOdds != 20 ||
		d.SlotsPayout != 200 || !d.SlotsEnabled || d.ChannelPointsPerCoin != 100 {
		t.Fatalf("defaults = %+v", d)
	}
}

func TestNormalizeChannelSettingsRequestBounds(t *testing.T) {
	r := validSettingsRequest()
	r.UnitName = sptr("\tpeanut\x00 \n bucks  ")
	r.ChannelPointsRewardID = sptr("  ")
	got, err := NormalizeChannelSettingsRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if got.UnitName != "peanut bucks" || got.ChannelPointsRewardID != nil {
		t.Fatalf("normalized = %+v", got)
	}

	// Inclusive edges are accepted.
	edge := validSettingsRequest()
	edge.StartBalance, edge.SlotsBet, edge.SlotsPayout = i64(MaxAmount), i64(MaxAmount), i64(MaxAmount)
	edge.SlotsOdds, edge.ChannelPointsPerCoin = i64(MaxOdds), i64(MaxChannelPointsPerCoin)
	if _, err := NormalizeChannelSettingsRequest(edge); err != nil {
		t.Fatalf("max edges rejected: %v", err)
	}
	edge.StartBalance, edge.SlotsBet, edge.SlotsPayout = i64(0), i64(1), i64(0)
	edge.SlotsOdds, edge.ChannelPointsPerCoin = i64(MinOdds), i64(1)
	if _, err := NormalizeChannelSettingsRequest(edge); err != nil {
		t.Fatalf("min edges rejected: %v", err)
	}

	for name, mutate := range map[string]func(*ChannelSettingsRequest){
		"odds 1":         func(r *ChannelSettingsRequest) { r.SlotsOdds = i64(1) },
		"bet 0":          func(r *ChannelSettingsRequest) { r.SlotsBet = i64(0) },
		"payout -1":      func(r *ChannelSettingsRequest) { r.SlotsPayout = i64(-1) },
		"start over max": func(r *ChannelSettingsRequest) { r.StartBalance = i64(MaxAmount + 1) },
		"rate 0":         func(r *ChannelSettingsRequest) { r.ChannelPointsPerCoin = i64(0) },
		"reward slash":   func(r *ChannelSettingsRequest) { r.ChannelPointsRewardID = sptr("a/b") },
		"unit too long":  func(r *ChannelSettingsRequest) { r.UnitName = sptr("123456789012345678901234567890123") },
	} {
		r := validSettingsRequest()
		mutate(&r)
		if _, err := NormalizeChannelSettingsRequest(r); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", name, err)
		}
	}
}

type memSettingsStore struct{ rows map[string]ChannelSettings }

func (m *memSettingsStore) LoadChannelSettings(_ context.Context, ch string) (ChannelSettings, bool, error) {
	r, ok := m.rows[ch]
	return r, ok, nil
}

func (m *memSettingsStore) UpsertChannelSettings(_ context.Context, ch string, s ChannelSettings) (ChannelSettings, error) {
	m.rows[ch] = s
	return s, nil
}

// A stored row the bot would clamp (set by hand in SQL) is shown as the bot
// applies it, not as stored.
func TestCurrencySettingsGetShowsEffectiveValues(t *testing.T) {
	store := &memSettingsStore{rows: map[string]ChannelSettings{
		"1": {UnitName: "   ", StartBalance: -5, SlotsBet: 0, SlotsOdds: 1, SlotsPayout: -1,
			SlotsEnabled: true, ChannelPointsRewardID: sptr("  "), ChannelPointsPerCoin: 0},
	}}
	got, err := NewCurrencySettingsServiceWithStore(store).Get(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	want := ChannelSettings{UnitName: DefaultUnitName, StartBalance: 0, SlotsBet: DefaultBet, SlotsOdds: DefaultOdds,
		SlotsPayout: 0, SlotsEnabled: true, ChannelPointsPerCoin: DefaultChannelPointsPerCoin}
	if !got.Configured || got.Settings.ChannelPointsRewardID != nil {
		t.Fatalf("got %+v", got)
	}
	got.Settings.ChannelPointsRewardID = nil
	if got.Settings != want {
		t.Fatalf("effective = %+v, want %+v", got.Settings, want)
	}
}

func TestCurrencySettingsRejectsBadChannel(t *testing.T) {
	svc := NewCurrencySettingsServiceWithStore(&memSettingsStore{rows: map[string]ChannelSettings{}})
	if _, err := svc.Get(context.Background(), " "); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("get blank channel err = %v", err)
	}
	if _, err := svc.Save(context.Background(), "", validSettingsRequest()); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("save blank channel err = %v", err)
	}
}
