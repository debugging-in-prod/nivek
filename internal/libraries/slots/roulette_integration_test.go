//go:build integration

// Runs !roulette against a real Postgres (CI "db-migrations" job):
//
//	go test -tags integration ./internal/libraries/slots/ -run Integration
package slots

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestIntegrationRouletteConcurrentSpins: concurrent spins by one chatter
// serialise on the row lock; the balance never goes negative, the ledger sums
// to the balance, and the start grant is given once.
func TestIntegrationRouletteConcurrentSpins(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ctx := context.Background()
	svc := newService(NewStore(sess), CryptoRoller{}, time.Now, NewSpinID)

	const workers, perWorker = 16, 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	counts := map[string]int{}
	for w := range workers {
		wg.Go(func() {
			sel := RouletteBet{Type: RouletteBetRed}
			if w%2 == 1 {
				sel = RouletteBet{Type: RouletteBetStraight, Number: w}
			}
			for range perWorker {
				res, err := svc.SpinRoulette(ctx, ch, "u1", "alice", "", 9, sel)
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
	var grants, bets int
	row, err := sess.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE reason = 'start_grant'), COUNT(*) FILTER (WHERE reason = 'roulette_bet') FROM nivek.channel_currency_ledger WHERE channel_twitch_id = $1`, ch)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&grants, &bets); err != nil || grants != 1 {
		t.Fatalf("start grants = %d (%v), want exactly 1", grants, err)
	}
	if bets != counts[RouletteResultWin]+counts[RouletteResultLoss] {
		t.Fatalf("roulette_bet rows = %d, spins = %v", bets, counts)
	}
	if counts[RouletteResultWin]+counts[RouletteResultLoss]+counts[StatusInsufficientFunds] != workers*perWorker {
		t.Fatalf("counts = %v", counts)
	}
}

// TestIntegrationRouletteNoDoubleSpend: two concurrent all-in bets; only one
// can be paid for.
func TestIntegrationRouletteNoDoubleSpend(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ctx := context.Background()
	// Pocket 2 is black: red always loses, so the first spin leaves 0.
	svc := newService(NewStore(sess), fixedRoller(2), time.Now, NewSpinID)
	if _, err := svc.Balance(ctx, ch, "u1", "alice"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	statuses := make([]string, 2)
	for i := range statuses {
		wg.Go(func() {
			res, err := svc.SpinRoulette(ctx, ch, "u1", "alice", "", DefaultStartBalance, RouletteBet{Type: RouletteBetRed})
			if err != nil {
				t.Error(err)
			}
			statuses[i] = res.Status
		})
	}
	wg.Wait()

	loss, broke := 0, 0
	for _, s := range statuses {
		switch s {
		case RouletteResultLoss:
			loss++
		case StatusInsufficientFunds:
			broke++
		}
	}
	if loss != 1 || broke != 1 {
		t.Fatalf("statuses = %v, want one loss and one insufficient_funds", statuses)
	}
	if b := storedBalance(t, sess, ch, "u1"); b != 0 {
		t.Fatalf("balance = %d, want 0", b)
	}
}

// fixedRoller always rolls v (mod n).
type fixedRoller int

func (f fixedRoller) Intn(n int) int { return int(f) % n }
