package slots

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// NivekSlotsService is the per-channel currency and the slot machine on it.
type NivekSlotsService interface {
	// Spin runs one !slots for a chatter in a channel: lazily grants the
	// starting balance, then (when slots are enabled and the balance covers the
	// bet) debits the bet, rolls 1-in-N, credits the payout on a win, and writes
	// the ledger, all in one transaction.
	Spin(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string) (SpinResult, error)
	// Balance lazily grants the starting balance and returns the balance.
	Balance(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (BalanceResult, error)
	// Settings returns the channel's resolved settings (defaults when unset).
	Settings(ctx context.Context, channelTwitchID string) (Settings, error)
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

func (s *nivekSlotsServiceImpl) Spin(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string) (SpinResult, error) {
	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return SpinResult{}, err
	}

	displayName := strings.TrimSpace(chatterDisplayName)
	if displayName == "" {
		displayName = chatterLogin
	}
	base := SpinResult{
		Bet:         settings.SlotsBet,
		UnitName:    settings.UnitName,
		DisplayName: displayName,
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

		if balance < settings.SlotsBet {
			// No spin: nothing debited, no roll, no overlay event. The lazy
			// grant (if any) still commits.
			result.Status = StatusInsufficientFunds
			result.NewBalance = balance
			result.CreatedAt = s.now().UTC()
			return nil
		}

		spinID := s.newID()
		balance -= settings.SlotsBet
		if err := tx.AppendLedger(LedgerEntry{
			ChannelTwitchID: channelTwitchID,
			ChatterTwitchID: chatterTwitchID,
			Delta:           -settings.SlotsBet,
			BalanceAfter:    balance,
			Reason:          ReasonSlotsBet,
			SpinID:          &spinID,
		}); err != nil {
			return err
		}

		win := rollWin(s.roller, settings.SlotsOdds)
		var payout int64
		if win {
			payout = settings.SlotsPayout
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
