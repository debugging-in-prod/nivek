//go:build integration

// Runs the channel-points credit against a real Postgres with database/init.sql
// (and the prod-apply files) applied: the CI "db-migrations" job. Helpers
// (integrationSession, uniqueChannels, ledgerSum, storedBalance) live in
// store_integration_test.go.
//
//	go test -tags integration ./internal/libraries/slots/ -run Integration
package slots

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/upper/db/v4"
)

func balanceRows(t *testing.T, sess db.Session, ch string) int {
	t.Helper()
	row, err := sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM nivek.channel_currency_balance WHERE channel_twitch_id = $1`, ch)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func redemptionLedgerRows(t *testing.T, sess db.Session, ch, redemptionID string) int {
	t.Helper()
	row, err := sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM nivek.channel_currency_ledger
		  WHERE channel_twitch_id = $1 AND redemption_id = $2 AND reason = $3`, ch, redemptionID, ReasonChannelPointsRedemption)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func itRedemption(ch, chatter, redemptionID string, cost int64) RedemptionCredit {
	return RedemptionCredit{
		ChannelTwitchID: ch,
		ChatterTwitchID: chatter,
		ChatterLogin:    chatter + "_login",
		RedemptionID:    redemptionID,
		RewardID:        "it-reward",
		RewardCost:      cost,
		Status:          RedemptionStatusUnfulfilled,
	}
}

func TestIntegrationChannelPointsCredit(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 3)
	ctx := context.Background()
	svc := newService(NewStore(sess), CryptoRoller{}, time.Now, NewSpinID)

	// ch[0]: opted in at the default rate. ch[1]: settings row, feature off.
	// ch[2]: no settings row at all.
	if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_settings
		(channel_twitch_id, channel_points_reward_id) VALUES ($1, 'it-reward')`, ch[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_settings
		(channel_twitch_id) VALUES ($1)`, ch[1]); err != nil {
		t.Fatal(err)
	}

	// The new columns do not change what !slots / !balance see.
	if s, err := svc.Settings(ctx, ch[0]); err != nil || s != DefaultSettings() {
		t.Fatalf("settings = %+v, %v", s, err)
	}

	res, err := svc.CreditRedemption(ctx, itRedemption(ch[0], "u1", "red-1", 250))
	if err != nil || res.Status != StatusRedemptionCredited || res.Coins != 2 || res.Balance != 102 || res.Remainder != 50 {
		t.Fatalf("credit = %+v, %v", res, err)
	}
	if sum, rows := ledgerSum(t, sess, ch[0], "u1"); sum != 102 || rows != 2 || storedBalance(t, sess, ch[0], "u1") != 102 {
		t.Fatalf("ledger sum=%d rows=%d, want 102 over 2 rows (grant, redemption)", sum, rows)
	}

	// Replay: nothing changes.
	again, err := svc.CreditRedemption(ctx, itRedemption(ch[0], "u1", "red-1", 250))
	if err != nil || again.Status != StatusRedemptionAlreadyCredited || again.Balance != 102 {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	if sum, rows := ledgerSum(t, sess, ch[0], "u1"); sum != 102 || rows != 2 {
		t.Fatalf("replay changed the ledger: sum=%d rows=%d", sum, rows)
	}
	if n := redemptionLedgerRows(t, sess, ch[0], "red-1"); n != 1 {
		t.Fatalf("redemption rows = %d, want 1", n)
	}

	// Below the rate: nothing.
	if res, err := svc.CreditRedemption(ctx, itRedemption(ch[0], "u9", "red-low", 99)); err != nil || res.Status != StatusRedemptionBelowRate {
		t.Fatalf("below rate = %+v, %v", res, err)
	}

	// Opt-in off: no balance row, no ledger row.
	for _, c := range ch[1:] {
		res, err := svc.CreditRedemption(ctx, itRedemption(c, "u1", "red-1", 1000))
		if err != nil || res.Status != StatusRedemptionNotConfigured {
			t.Fatalf("%s: %+v, %v", c, res, err)
		}
		if n := balanceRows(t, sess, c); n != 0 {
			t.Fatalf("%s: opt-in off created %d balance rows", c, n)
		}
		if _, rows := ledgerSum(t, sess, c, "u1"); rows != 0 {
			t.Fatalf("%s: opt-in off wrote the ledger", c)
		}
	}

	// Custom rate.
	if _, err := sess.SQL().ExecContext(ctx, `UPDATE nivek.channel_currency_settings
		SET channel_points_reward_id = 'it-reward', channel_points_per_coin = 25 WHERE channel_twitch_id = $1`, ch[1]); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.CreditRedemption(ctx, itRedemption(ch[1], "u1", "red-1", 100)); err != nil || res.Status != StatusRedemptionCredited || res.Coins != 4 {
		t.Fatalf("custom rate = %+v, %v", res, err)
	}

	// The DB CHECK rejects a zero rate.
	if _, err := sess.SQL().ExecContext(ctx, `UPDATE nivek.channel_currency_settings
		SET channel_points_per_coin = 0 WHERE channel_twitch_id = $1`, ch[1]); err == nil {
		t.Fatal("channel_points_per_coin = 0 accepted by the database")
	}

	// The partial unique index is the real guarantee, independent of Go.
	if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_ledger
		(channel_twitch_id, chatter_twitch_id, delta, balance_after, reason, redemption_id)
		VALUES ($1, 'u5', 1, 1, 'channel_points_redemption', 'red-1')`, ch[0]); err == nil {
		t.Fatal("duplicate (channel, redemption_id) accepted by the database")
	}
}

func TestIntegrationChannelPointsConcurrentDuplicates(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)
	ctx := context.Background()
	svc := newService(NewStore(sess), CryptoRoller{}, time.Now, NewSpinID)

	if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_settings
		(channel_twitch_id, channel_points_reward_id, channel_points_per_coin) VALUES ($1, 'it-reward', 100)`, ch[0]); err != nil {
		t.Fatal(err)
	}

	// N concurrent deliveries of one redemption for a chatter with no balance
	// row yet: exactly one credit and exactly one start grant.
	const n = 12
	var wg sync.WaitGroup
	statuses := make([]string, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.CreditRedemption(ctx, itRedemption(ch[0], "u1", "red-dup", 1000))
			statuses[i], errs[i] = res.Status, err
		}()
	}
	close(start)
	wg.Wait()

	credited := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("delivery %d: %v", i, errs[i])
		}
		switch statuses[i] {
		case StatusRedemptionCredited:
			credited++
		case StatusRedemptionAlreadyCredited:
		default:
			t.Fatalf("delivery %d: status %q", i, statuses[i])
		}
	}
	if credited != 1 {
		t.Fatalf("credited %d times, want exactly 1", credited)
	}
	if n := redemptionLedgerRows(t, sess, ch[0], "red-dup"); n != 1 {
		t.Fatalf("redemption ledger rows = %d, want 1", n)
	}
	if sum, rows := ledgerSum(t, sess, ch[0], "u1"); sum != 110 || rows != 2 || storedBalance(t, sess, ch[0], "u1") != 110 {
		t.Fatalf("ledger sum=%d rows=%d balance=%d, want 110 over 2 rows", sum, rows, storedBalance(t, sess, ch[0], "u1"))
	}
}

// TestIntegrationRewardChannels: the opted-in channel list core-api keeps
// redemption subscriptions for reads only rows with a usable reward id.
func TestIntegrationRewardChannels(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 5)
	ctx := context.Background()
	svc := newService(NewStore(sess), CryptoRoller{}, time.Now, NewSpinID)

	for i, reward := range []any{"it-reward-a", nil, "   ", "bad reward!", "it-reward-b"} {
		if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_settings
			(channel_twitch_id, channel_points_reward_id) VALUES ($1, $2)`, ch[i], reward); err != nil {
			t.Fatal(err)
		}
	}

	got, err := svc.RewardChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]bool{}
	for _, c := range got {
		in[c] = true
	}
	for i, want := range []bool{true, false, false, false, true} {
		if in[ch[i]] != want {
			t.Fatalf("channel %d (%s) listed = %v, want %v (got %v)", i, ch[i], in[ch[i]], want, got)
		}
		configured, err := svc.RewardConfigured(ctx, ch[i])
		if err != nil || configured != want {
			t.Fatalf("RewardConfigured(%d) = %v, %v; want %v", i, configured, err, want)
		}
	}
}
