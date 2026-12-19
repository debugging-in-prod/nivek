//go:build integration

package slots

import (
	"context"
	"testing"
)

// TestIntegrationChannelSettingsUpsert saves dashboard settings through the
// real upsert, reads them back (and through the bot's own LoadSettings /
// LoadChannelPointsSettings), then replaces them with channel points off.
func TestIntegrationChannelSettingsUpsert(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ctx := context.Background()
	svc := NewCurrencySettingsServiceWithStore(&dbStore{sess: sess})

	got, err := svc.Get(ctx, ch)
	if err != nil {
		t.Fatal(err)
	}
	if got.Configured || got.Settings.UnitName != DefaultUnitName || got.Settings.ChannelPointsRewardID != nil {
		t.Fatalf("no-row get = %+v", got)
	}

	req := ChannelSettingsRequest{
		UnitName: sptr(" peanut  bucks "), StartBalance: i64(250), SlotsBet: i64(5), SlotsOdds: i64(10),
		SlotsPayout: i64(75), SlotsEnabled: bptr(false), ChannelPointsRewardID: sptr(" reward-1 "), ChannelPointsPerCoin: i64(50),
	}
	saved, err := svc.Save(ctx, ch, req)
	if err != nil {
		t.Fatal(err)
	}
	read, err := svc.Get(ctx, ch)
	if err != nil {
		t.Fatal(err)
	}
	for label, r := range map[string]ChannelSettingsResponse{"save": saved, "get": read} {
		s := r.Settings
		if !r.Configured || s.UnitName != "peanut bucks" || s.StartBalance != 250 || s.SlotsBet != 5 || s.SlotsOdds != 10 ||
			s.SlotsPayout != 75 || s.SlotsEnabled || s.ChannelPointsRewardID == nil || *s.ChannelPointsRewardID != "reward-1" ||
			s.ChannelPointsPerCoin != 50 {
			t.Fatalf("%s = %+v", label, r)
		}
	}

	// The bot's read paths see the same row.
	store := NewStore(sess)
	bot, found, err := store.LoadSettings(ctx, ch)
	if err != nil || !found || bot.UnitName != "peanut bucks" || bot.SlotsEnabled {
		t.Fatalf("LoadSettings = %+v %v %v", bot, found, err)
	}
	cp, found, err := store.LoadChannelPointsSettings(ctx, ch)
	if err != nil || !found || cp.RewardID != "reward-1" || cp.PointsPerCoin != 50 {
		t.Fatalf("LoadChannelPointsSettings = %+v %v %v", cp, found, err)
	}

	// Replace: blank reward id is stored as NULL.
	req.ChannelPointsRewardID = sptr("")
	req.SlotsEnabled = bptr(true)
	if _, err := svc.Save(ctx, ch, req); err != nil {
		t.Fatal(err)
	}
	read, err = svc.Get(ctx, ch)
	if err != nil || read.Settings.ChannelPointsRewardID != nil || !read.Settings.SlotsEnabled {
		t.Fatalf("after replace = %+v %v", read, err)
	}
	var isNull bool
	row, err := sess.SQL().QueryRowContext(ctx,
		`SELECT channel_points_reward_id IS NULL FROM nivek.channel_currency_settings WHERE channel_twitch_id = $1`, ch)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&isNull); err != nil || !isNull {
		t.Fatalf("reward id NULL = %v %v", isNull, err)
	}
}
