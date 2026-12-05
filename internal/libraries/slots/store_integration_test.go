//go:build integration

// Runs the slots service against a real Postgres with database/init.sql (and
// the prod-apply files) applied: the CI "db-migrations" job. Uses the same
// POSTGRES_* env vars and connection path as core-api.
//
//	go test -tags integration ./internal/libraries/slots/ -run Integration
package slots

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/upper/db/v4"
)

func integrationSession(t *testing.T) db.Session {
	t.Helper()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	opts := *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection]
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return sess
}

// uniqueChannels returns channel ids no other test row uses, and removes every
// row for them afterwards.
func uniqueChannels(t *testing.T, sess db.Session, n int) []string {
	t.Helper()
	tag := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000_000)
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("it_slots_%s_%d", tag, i)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, ch := range out {
			for _, table := range []string{TableBalance, TableLedger, TableSettings} {
				_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.`+table+` WHERE channel_twitch_id = $1`, ch)
			}
		}
	})
	return out
}

func ledgerSum(t *testing.T, sess db.Session, ch, chatter string) (sum int64, rows int) {
	t.Helper()
	row, err := sess.SQL().QueryRowContext(context.Background(),
		`SELECT COALESCE(SUM(delta), 0), COUNT(*) FROM nivek.channel_currency_ledger WHERE channel_twitch_id = $1 AND chatter_twitch_id = $2`, ch, chatter)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&sum, &rows); err != nil {
		t.Fatal(err)
	}
	return sum, rows
}

func storedBalance(t *testing.T, sess db.Session, ch, chatter string) int64 {
	t.Helper()
	row, err := sess.SQL().QueryRowContext(context.Background(),
		`SELECT balance FROM nivek.channel_currency_balance WHERE channel_twitch_id = $1 AND chatter_twitch_id = $2`, ch, chatter)
	if err != nil {
		t.Fatal(err)
	}
	var b int64
	if err := row.Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIntegrationSlotsSpinAndBalance(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 2)
	ctx := context.Background()

	// Lose (roll 3), then win (roll 0, reel 1).
	r := &scriptRoller{script: []int{3, 0, 1, 2, 0, 1}}
	svc := newService(NewStore(sess), r, time.Now, NewSpinID)

	// Lazy grant exactly once across repeated balance reads.
	for range 3 {
		b, err := svc.Balance(ctx, ch[0], "u1", "alice")
		if err != nil || b.Balance != 100 || b.UnitName != "coins" {
			t.Fatalf("balance = %+v, %v", b, err)
		}
	}
	if _, rows := ledgerSum(t, sess, ch[0], "u1"); rows != 1 {
		t.Fatalf("ledger rows after grant = %d, want 1", rows)
	}

	lose, err := svc.Spin(ctx, ch[0], "u1", "alice", "Alice")
	if err != nil || lose.Status != StatusLose || lose.NewBalance != 90 {
		t.Fatalf("lose = %+v, %v", lose, err)
	}
	win, err := svc.Spin(ctx, ch[0], "u1", "alice", "Alice")
	if err != nil || win.Status != StatusWin || win.NewBalance != 280 || win.Payout != 200 {
		t.Fatalf("win = %+v, %v", win, err)
	}
	if win.Symbols != [3]string{SymbolLemon, SymbolLemon, SymbolLemon} || win.SpinID == lose.SpinID {
		t.Fatalf("win symbols/id = %v %q", win.Symbols, win.SpinID)
	}
	if sum, rows := ledgerSum(t, sess, ch[0], "u1"); sum != 280 || rows != 4 || storedBalance(t, sess, ch[0], "u1") != 280 {
		t.Fatalf("ledger sum=%d rows=%d, want 280 over 4 rows (grant, bet, bet, win)", sum, rows)
	}

	// Per-channel settings and isolation: same chatter, other channel.
	if _, err := sess.SQL().ExecContext(ctx, `INSERT INTO nivek.channel_currency_settings
		(channel_twitch_id, unit_name, start_balance, slots_bet, slots_odds, slots_payout) VALUES ($1, 'beans', 15, 10, 2, 0)`, ch[1]); err != nil {
		t.Fatal(err)
	}
	r2 := &scriptRoller{script: []int{1, 0, 1, 2}}
	svc2 := newService(NewStore(sess), r2, time.Now, NewSpinID)
	other, err := svc2.Spin(ctx, ch[1], "u1", "alice", "")
	if err != nil || other.Status != StatusLose || other.NewBalance != 5 || other.UnitName != "beans" {
		t.Fatalf("other channel spin = %+v, %v", other, err)
	}
	// Insufficient funds: no debit, no roll, no ledger row.
	calls := r2.count()
	broke, err := svc2.Spin(ctx, ch[1], "u1", "alice", "")
	if err != nil || broke.Status != StatusInsufficientFunds || broke.NewBalance != 5 || r2.count() != calls {
		t.Fatalf("insufficient = %+v, %v (rolls %d -> %d)", broke, err, calls, r2.count())
	}
	if sum, rows := ledgerSum(t, sess, ch[1], "u1"); sum != 5 || rows != 2 {
		t.Fatalf("other channel ledger sum=%d rows=%d", sum, rows)
	}
	if storedBalance(t, sess, ch[0], "u1") != 280 {
		t.Fatal("first channel balance changed by the second channel's spins")
	}

	// Disabled machine: no spin, no row.
	if _, err := sess.SQL().ExecContext(ctx, `UPDATE nivek.channel_currency_settings SET slots_enabled = FALSE WHERE channel_twitch_id = $1`, ch[1]); err != nil {
		t.Fatal(err)
	}
	if d, err := svc2.Spin(ctx, ch[1], "u2", "bob", ""); err != nil || d.Status != StatusDisabled {
		t.Fatalf("disabled = %+v, %v", d, err)
	}
	if _, rows := ledgerSum(t, sess, ch[1], "u2"); rows != 0 {
		t.Fatal("disabled machine wrote the ledger")
	}

	// The CHECK constraint is the last line of defence.
	if _, err := sess.SQL().ExecContext(ctx, `UPDATE nivek.channel_currency_balance SET balance = -1 WHERE channel_twitch_id = $1`, ch[0]); err == nil {
		t.Fatal("negative balance accepted by the database")
	}
}

func TestIntegrationSlotsConcurrentSpins(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ctx := context.Background()
	svc := newService(NewStore(sess), CryptoRoller{}, time.Now, NewSpinID)

	const workers, perWorker = 16, 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	counts := map[string]int{}
	for range workers {
		wg.Go(func() {
			for range perWorker {
				res, err := svc.Spin(ctx, ch, "u1", "alice", "")
				if err != nil {
					t.Error(err)
					return
				}
				if res.NewBalance < 0 {
					t.Errorf("negative balance %d", res.NewBalance)
				}
				mu.Lock()
				counts[res.Status]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	final := storedBalance(t, sess, ch, "u1")
	sum, rows := ledgerSum(t, sess, ch, "u1")
	if final < 0 || sum != final {
		t.Fatalf("final balance %d, ledger sum %d (rows %d), counts %v", final, sum, rows, counts)
	}
	grants := 0
	row, err := sess.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM nivek.channel_currency_ledger WHERE channel_twitch_id = $1 AND reason = 'start_grant'`, ch)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&grants); err != nil || grants != 1 {
		t.Fatalf("start grants = %d (%v), want exactly 1 under concurrent first spins", grants, err)
	}
	if counts[StatusWin]+counts[StatusLose]+counts[StatusInsufficientFunds] != workers*perWorker {
		t.Fatalf("counts = %v", counts)
	}
	t.Logf("concurrent spins: %v, final balance %d", counts, final)
}
