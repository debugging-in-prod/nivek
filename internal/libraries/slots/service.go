package slots

import (
	"context"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// NivekSlotsService is the per-channel currency and the slot machine on it.
type NivekSlotsService interface {
	// Spin runs one !slots for a chatter in a channel: lazily grants the
	// starting balance, then (when slots are enabled and the balance covers the
	// bet) debits the bet, rolls 1-in-N, credits the payout on a win, and writes
	// the ledger, all in one transaction. bet 0 means the channel's default
	// bet; otherwise it must be 1..MaxAmount (else ErrInvalidRequest).
	Spin(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64) (SpinResult, error)
	// Balance lazily grants the starting balance and returns the balance.
	Balance(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (BalanceResult, error)
	// Refill credits DefaultRefill when, and only when, the chatter's balance
	// in the channel is exactly 0 (a missing row counts as 0). It never applies
	// the starting grant.
	Refill(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (RefillResult, error)
	// Settings returns the channel's resolved settings (defaults when unset).
	Settings(ctx context.Context, channelTwitchID string) (Settings, error)
	// Leaderboard returns the channel's top LeaderboardSize balances above 0,
	// highest first, with the channel's unit name. Read-only: it grants
	// nothing, and it works whether or not slots are enabled.
	Leaderboard(ctx context.Context, channelTwitchID string) (LeaderboardResult, error)
}

type nivekSlotsServiceImpl struct {
	store  Store
	roller Roller
	now    func() time.Time
	newID  func() string
}

// NewService builds the production service: Postgres store, crypto/rand rolls.
func NewService(svc nivek.NivekService) NivekSlotsService {
	return newService(NewStore(svc.Postgres().GetDefaultConnection()), CryptoRoller{}, time.Now, NewSpinID)
}

// newService is the injectable constructor used by tests.
func newService(store Store, roller Roller, now func() time.Time, newID func() string) *nivekSlotsServiceImpl {
	return &nivekSlotsServiceImpl{store: store, roller: roller, now: now, newID: newID}
}

func (s *nivekSlotsServiceImpl) Settings(ctx context.Context, channelTwitchID string) (Settings, error) {
	row, found, err := s.store.LoadSettings(ctx, channelTwitchID)
	if err != nil {
		return Settings{}, err
	}
	return ResolveSettings(row, found), nil
}

func (s *nivekSlotsServiceImpl) Spin(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64) (SpinResult, error) {
	// 0 is "no custom bet". Anything else is checked here as well as at the
	// HTTP layer, so no caller can place a negative or overflow-sized bet.
	if bet != 0 {
		if err := validateBet(bet); err != nil {
			return SpinResult{}, fmt.Errorf("slots spin %s/%s: %w", channelTwitchID, chatterTwitchID, err)
		}
	}

	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return SpinResult{}, err
	}
	if bet == 0 {
		bet = settings.SlotsBet
	}

	displayName := strings.TrimSpace(chatterDisplayName)
	if displayName == "" {
		displayName = chatterLogin
	}
	base := SpinResult{
		Bet:          bet,
		UnitName:     settings.UnitName,
		DisplayName:  displayName,
		DefaultBet:   settings.SlotsBet,
		RefillAmount: DefaultRefill,
	}

	if !settings.SlotsEnabled {
		// No spin, no debit, no lazy grant: a disabled machine touches nothing.
		base.Status = StatusDisabled
		base.CreatedAt = s.now().UTC()
		return base, nil
	}

	var result SpinResult
	err = s.store.InTx(ctx, func(tx Tx) error {
		// Reset per attempt: the store may retry fn.
		result = base

		balance, err := ensureAndLock(tx, channelTwitchID, chatterTwitchID, chatterLogin, settings.StartBalance)
		if err != nil {
			return err
		}

		// The bet is checked against the locked balance, so a custom bet can
		// never exceed what the chatter has, even under concurrent spins.
		if balance < bet {
			// No spin: nothing debited, no roll, no overlay event. The lazy
			// grant (if any) still commits.
			result.Status = StatusInsufficientFunds
			result.NewBalance = balance
			result.CreatedAt = s.now().UTC()
			return nil
		}

		spinID := s.newID()
		balance -= bet
		if err := tx.AppendLedger(LedgerEntry{
			ChannelTwitchID: channelTwitchID,
			ChatterTwitchID: chatterTwitchID,
			Delta:           -bet,
			BalanceAfter:    balance,
			Reason:          ReasonSlotsBet,
			SpinID:          &spinID,
		}); err != nil {
			return err
		}

		win := rollWin(s.roller, settings.SlotsOdds)
		var payout int64
		if win {
			payout = WinPayout(bet, settings)
			if payout > 0 {
				credited := saturatingAdd(balance, payout)
				// The delta is what was actually credited, so the ledger
				// always sums to the balance even in the (practically
				// unreachable) saturating case.
				delta := credited - balance
				balance = credited
				if err := tx.AppendLedger(LedgerEntry{
					ChannelTwitchID: channelTwitchID,
					ChatterTwitchID: chatterTwitchID,
					Delta:           delta,
					BalanceAfter:    balance,
					Reason:          ReasonSlotsWin,
					SpinID:          &spinID,
				}); err != nil {
					return err
				}
			}
		}

		if err := tx.SetBalance(channelTwitchID, chatterTwitchID, chatterLogin, balance); err != nil {
			return err
		}

		result.SpinID = spinID
		result.Status = StatusLose
		if win {
			result.Status = StatusWin
		}
		result.Symbols = reels(s.roller, win)
		result.Payout = payout
		result.NewBalance = balance
		result.CreatedAt = s.now().UTC()
		return nil
	})
	if err != nil {
		return SpinResult{}, fmt.Errorf("slots spin %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return result, nil
}

func (s *nivekSlotsServiceImpl) Balance(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (BalanceResult, error) {
	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return BalanceResult{}, err
	}

	var balance int64
	err = s.store.InTx(ctx, func(tx Tx) error {
		b, err := ensureAndLock(tx, channelTwitchID, chatterTwitchID, chatterLogin, settings.StartBalance)
		balance = b
		return err
	})
	if err != nil {
		return BalanceResult{}, fmt.Errorf("currency balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return BalanceResult{Balance: balance, UnitName: settings.UnitName}, nil
}

func (s *nivekSlotsServiceImpl) Refill(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (RefillResult, error) {
	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return RefillResult{}, err
	}
	base := RefillResult{UnitName: settings.UnitName}

	if !settings.SlotsEnabled {
		// Same as a disabled spin: no grant, no row, nothing touched.
		base.Status = StatusDisabled
		return base, nil
	}

	var result RefillResult
	err = s.store.InTx(ctx, func(tx Tx) error {
		// Reset per attempt: the store may retry fn.
		result = base

		// A missing row counts as 0. Ensure it with 0, not the starting
		// balance: the start grant would leave the chatter at 100 and make
		// this refill refuse. The empty row is never committed on its own,
		// because a 0 balance is always refilled below in this transaction.
		if _, err := tx.EnsureBalance(channelTwitchID, chatterTwitchID, chatterLogin, 0); err != nil {
			return err
		}
		// The row lock serialises concurrent refills: the second one waits,
		// then sees the first one's credit and refuses.
		balance, err := tx.LockBalance(channelTwitchID, chatterTwitchID)
		if err != nil {
			return err
		}
		if balance != 0 {
			result.Status = StatusNotEmpty
			result.Balance = balance
			return nil
		}

		balance = DefaultRefill
		if err := tx.AppendLedger(LedgerEntry{
			ChannelTwitchID: channelTwitchID,
			ChatterTwitchID: chatterTwitchID,
			Delta:           DefaultRefill,
			BalanceAfter:    balance,
			Reason:          ReasonSlotsRefill,
		}); err != nil {
			return err
		}
		if err := tx.SetBalance(channelTwitchID, chatterTwitchID, chatterLogin, balance); err != nil {
			return err
		}
		result.Status = StatusRefilled
		result.Balance = balance
		result.Amount = DefaultRefill
		return nil
	})
	if err != nil {
		return RefillResult{}, fmt.Errorf("slots refill %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return result, nil
}

func (s *nivekSlotsServiceImpl) Leaderboard(ctx context.Context, channelTwitchID string) (LeaderboardResult, error) {
	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return LeaderboardResult{}, err
	}
	entries, err := s.store.TopBalances(ctx, channelTwitchID, LeaderboardSize)
	if err != nil {
		return LeaderboardResult{}, err
	}
	if entries == nil {
		entries = []LeaderboardEntry{}
	}
	return LeaderboardResult{Entries: entries, UnitName: settings.UnitName}, nil
}

// WinPayout is the gross payout of a winning spin of bet: the channel's
// payout-to-bet ratio applied to the actual bet, floor(bet * SlotsPayout /
// SlotsBet). With the defaults (200 / 10) that is 20x the bet, and a bet of
// exactly SlotsBet always pays exactly SlotsPayout. The product is computed in
// 128 bits, so it cannot overflow; a quotient beyond int64 saturates (the
// caller's saturating add then caps the balance).
func WinPayout(bet int64, settings Settings) int64 {
	if bet <= 0 || settings.SlotsPayout <= 0 || settings.SlotsBet <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(bet), uint64(settings.SlotsPayout))
	div := uint64(settings.SlotsBet)
	if hi >= div {
		// The quotient would not fit in 64 bits (Div64 panics on this).
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, div)
	if q > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(q)
}

// ensureAndLock performs the lazy starting grant (with its ledger row, only
// when the row was actually created) and returns the locked balance.
func ensureAndLock(tx Tx, channelTwitchID, chatterTwitchID, chatterLogin string, start int64) (int64, error) {
	inserted, err := tx.EnsureBalance(channelTwitchID, chatterTwitchID, chatterLogin, start)
	if err != nil {
		return 0, err
	}
	if inserted {
		if err := tx.AppendLedger(LedgerEntry{
			ChannelTwitchID: channelTwitchID,
			ChatterTwitchID: chatterTwitchID,
			Delta:           start,
			BalanceAfter:    start,
			Reason:          ReasonStartGrant,
		}); err != nil {
			return 0, err
		}
	}
	return tx.LockBalance(channelTwitchID, chatterTwitchID)
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
