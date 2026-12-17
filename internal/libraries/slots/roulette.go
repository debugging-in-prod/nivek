package slots

// Roulette: a European single-zero wheel (pockets 0-36) on the same
// per-channel currency as !slots.
//
// One !roulette is one bet on one spin, settled instantly:
//
//	straight  a single number 0..36       pays 36x gross (stake back + 35x)
//	red/black the colour of the pocket    pays  2x gross (stake back + 1x)
//	even/odd  the parity of the pocket    pays  2x gross
//
// Pocket 0 is green: it is neither red, black, even nor odd, so it loses every
// outside bet. Only a straight bet on 0 wins on 0.
//
// Everything else is the !slots machinery: the same balance, ledger and
// settings tables, the same lazy starting grant, the bet checked against the
// row-locked balance (SELECT ... FOR UPDATE) inside Store.InTx, crypto/rand
// rejection-sampled rolls (CryptoRoller), and 128-bit capped payout math. The
// ledger rows use their own reasons (ReasonRouletteBet, ReasonRouletteWin), so
// no schema change is needed. Roulette follows the channel's slots_enabled
// switch: a channel that turned its currency games off gets neither.

import (
	"context"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// Ledger reasons of a roulette spin. reason is unconstrained TEXT, so they
// need no migration.
const (
	ReasonRouletteBet = "roulette_bet"
	ReasonRouletteWin = "roulette_win"
)

// Roulette bet types. Stable lowercase strings: they are the overlay payload's
// bet_type, so renaming one breaks the overlay contract.
const (
	RouletteBetStraight = "straight"
	RouletteBetRed      = "red"
	RouletteBetBlack    = "black"
	RouletteBetEven     = "even"
	RouletteBetOdd      = "odd"
)

// Pocket colours, as sent in the overlay payload.
const (
	RouletteColorGreen = "green"
	RouletteColorRed   = "red"
	RouletteColorBlack = "black"
)

// Roulette results. A roulette spin is "win" or "loss" (the overlay contract
// says "loss", unlike slots' "lose"); StatusInsufficientFunds and
// StatusDisabled are shared with slots and mean no spin happened.
const (
	RouletteResultWin  = StatusWin
	RouletteResultLoss = "loss"
)

const (
	// RoulettePockets is the number of pockets on a single-zero wheel (0-36).
	RoulettePockets = 37
	// RouletteMaxNumber is the highest pocket number.
	RouletteMaxNumber = RoulettePockets - 1
	// RouletteStraightMultiplier is the gross payout of a winning straight
	// bet: the stake back plus 35 to 1.
	RouletteStraightMultiplier = 36
	// RouletteOutsideMultiplier is the gross payout of a winning red, black,
	// even or odd bet: the stake back plus 1 to 1.
	RouletteOutsideMultiplier = 2
)

// rouletteRed is the standard European red set; every other pocket from 1 to
// 36 is black, and 0 is green.
var rouletteRed = [RoulettePockets]bool{
	1: true, 3: true, 5: true, 7: true, 9: true, 12: true, 14: true, 16: true, 18: true,
	19: true, 21: true, 23: true, 25: true, 27: true, 30: true, 32: true, 34: true, 36: true,
}

// RouletteBet is one validated bet selection. Number is only meaningful for a
// straight bet.
type RouletteBet struct {
	Type   string
	Number int
}

// Value is the bet's bet_value as the overlay and the wire carry it: the
// number ("0".."36") for a straight bet, otherwise the bet type itself.
func (b RouletteBet) Value() string {
	if b.Type == RouletteBetStraight {
		return strconv.Itoa(b.Number)
	}
	return b.Type
}

// Multiplier is the gross payout multiplier of a winning bet of this type.
func (b RouletteBet) Multiplier() int64 {
	if b.Type == RouletteBetStraight {
		return RouletteStraightMultiplier
	}
	return RouletteOutsideMultiplier
}

// Wins reports whether the bet wins on pocket. Pocket 0 loses every outside
// bet.
func (b RouletteBet) Wins(pocket int) bool {
	if pocket < 0 || pocket > RouletteMaxNumber {
		return false
	}
	switch b.Type {
	case RouletteBetStraight:
		return pocket == b.Number
	case RouletteBetRed:
		return RoulettePocketColor(pocket) == RouletteColorRed
	case RouletteBetBlack:
		return RoulettePocketColor(pocket) == RouletteColorBlack
	case RouletteBetEven:
		return pocket != 0 && pocket%2 == 0
	case RouletteBetOdd:
		return pocket%2 == 1
	}
	return false
}

// RoulettePocketColor is the colour of a pocket: green for 0, red or black
// for 1-36 (European layout).
func RoulettePocketColor(pocket int) string {
	switch {
	case pocket == 0:
		return RouletteColorGreen
	case pocket > 0 && pocket <= RouletteMaxNumber && rouletteRed[pocket]:
		return RouletteColorRed
	default:
		return RouletteColorBlack
	}
}

// ParseRouletteBet validates a (bet_type, bet_value) pair from the wire. A
// straight bet's value is a number 0..36 (decimal digits only); an outside
// bet's value must equal its type. Case and surrounding spaces are ignored.
// Errors wrap ErrInvalidRequest.
func ParseRouletteBet(betType, betValue string) (RouletteBet, error) {
	t := strings.ToLower(strings.TrimSpace(betType))
	v := strings.ToLower(strings.TrimSpace(betValue))
	switch t {
	case RouletteBetStraight:
		n, ok := parseRouletteNumber(v)
		if !ok {
			return RouletteBet{}, invalid("bet_value must be a number 0-36")
		}
		return RouletteBet{Type: t, Number: n}, nil
	case RouletteBetRed, RouletteBetBlack, RouletteBetEven, RouletteBetOdd:
		if v != t {
			return RouletteBet{}, invalid("bet_value must match bet_type")
		}
		return RouletteBet{Type: t}, nil
	}
	return RouletteBet{}, invalid("bet_type must be straight, red, black, even or odd")
}

// ParseRouletteSelection reads a chat bet word: a number 0..36 is a straight
// bet, and red / black / even / odd (any case) are outside bets. ok is false
// for anything else.
func ParseRouletteSelection(word string) (RouletteBet, bool) {
	w := strings.ToLower(strings.TrimSpace(word))
	if n, ok := parseRouletteNumber(w); ok {
		return RouletteBet{Type: RouletteBetStraight, Number: n}, true
	}
	switch w {
	case RouletteBetRed, RouletteBetBlack, RouletteBetEven, RouletteBetOdd:
		return RouletteBet{Type: w}, true
	}
	return RouletteBet{}, false
}

// parseRouletteNumber accepts one or two ASCII digits with a value 0..36, so
// "+5", "-0", " 7" and "1e1" are rejected.
func parseRouletteNumber(s string) (int, bool) {
	if len(s) == 0 || len(s) > 2 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if n > RouletteMaxNumber {
		return 0, false
	}
	return n, true
}

// RoulettePayout is the gross payout of a winning bet: bet * multiplier,
// computed in 128 bits and capped at math.MaxInt64, so it cannot overflow.
// The caller's saturating add then caps the balance.
func RoulettePayout(bet int64, b RouletteBet) int64 {
	if bet <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(bet), uint64(b.Multiplier()))
	if hi != 0 || lo > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(lo)
}

// RouletteResult is the outcome of one !roulette. For StatusInsufficientFunds
// and StatusDisabled, SpinID is empty, Pocket and Color are unset, Payout is 0
// and NewBalance is the unchanged balance (0 when disabled: no balance is
// read).
type RouletteResult struct {
	SpinID      string
	Status      string // RouletteResultWin, RouletteResultLoss, StatusInsufficientFunds or StatusDisabled
	Bet         int64
	Selection   RouletteBet
	Pocket      int
	Color       string
	Payout      int64 // gross payout credited on a win; 0 otherwise
	NewBalance  int64
	UnitName    string
	DisplayName string
	CreatedAt   time.Time
	// RefillAmount lets the bot word its "out of coins" reply.
	RefillAmount int64
}

// IsSpin reports whether the wheel was actually spun (the bet was taken), i.e.
// whether an overlay event should be emitted.
func (r RouletteResult) IsSpin() bool {
	return r.Status == RouletteResultWin || r.Status == RouletteResultLoss
}

// RouletteSpinRequest is the body of POST /bot/roulette/spin.
type RouletteSpinRequest struct {
	ChannelTwitchID    string `json:"channel_twitch_id"`
	ChannelLogin       string `json:"channel_login"`
	ChatterTwitchID    string `json:"chatter_twitch_id"`
	ChatterLogin       string `json:"chatter_login"`
	ChatterDisplayName string `json:"chatter_display_name"`
	// Bet is the stake: required, 1..MaxAmount (otherwise 400). A bet above
	// the chatter's balance is StatusInsufficientFunds.
	Bet int64 `json:"bet"`
	// BetType is straight, red, black, even or odd; BetValue is "0".."36"
	// for straight and equal to BetType otherwise.
	BetType  string `json:"bet_type"`
	BetValue string `json:"bet_value"`
}

// RouletteSpinResponse is the response of POST /bot/roulette/spin. Pocket and
// Color are only meaningful when Status is win or loss.
type RouletteSpinResponse struct {
	Status       string `json:"status"`
	SpinID       string `json:"spin_id"`
	BetType      string `json:"bet_type"`
	BetValue     string `json:"bet_value"`
	Pocket       int    `json:"pocket"`
	Color        string `json:"color"`
	Bet          int64  `json:"bet"`
	Payout       int64  `json:"payout"`
	NewBalance   int64  `json:"new_balance"`
	UnitName     string `json:"unit_name"`
	RefillAmount int64  `json:"refill_amount"`
}

// ValidateRouletteSpinRequest checks a spin request's identity fields, its bet
// amount and its bet selection, and returns the parsed selection.
func ValidateRouletteSpinRequest(r RouletteSpinRequest) (RouletteBet, error) {
	if err := validateIdentity(r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin); err != nil {
		return RouletteBet{}, err
	}
	if utf8.RuneCountInString(r.ChatterDisplayName) > MaxDisplayNameLen {
		return RouletteBet{}, invalid("chatter_display_name too long")
	}
	if len(r.ChannelLogin) > MaxLoginLen {
		return RouletteBet{}, invalid("channel_login too long")
	}
	if err := validateBet(r.Bet); err != nil {
		return RouletteBet{}, err
	}
	return ParseRouletteBet(r.BetType, r.BetValue)
}

// NivekRouletteService spins the roulette wheel on the channel currency.
type NivekRouletteService interface {
	// SpinRoulette runs one !roulette: lazily grants the starting balance,
	// then (when the channel's currency games are enabled and the balance
	// covers bet) debits bet, spins one pocket 0..36, credits the payout on a
	// win, and writes the ledger, all in one transaction. bet must be
	// 1..MaxAmount and sel a valid selection (else ErrInvalidRequest).
	SpinRoulette(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64, sel RouletteBet) (RouletteResult, error)
}

// NewRouletteService builds the production roulette service: the same
// Postgres store and crypto/rand roller as slots.
func NewRouletteService(svc nivek.NivekService) NivekRouletteService {
	return newService(NewStore(svc.Postgres().GetDefaultConnection()), CryptoRoller{}, time.Now, NewSpinID)
}

func (s *nivekSlotsServiceImpl) SpinRoulette(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64, sel RouletteBet) (RouletteResult, error) {
	// Checked here as well as at the HTTP layer, so no caller can place a
	// zero, negative or overflow-sized bet, or an impossible selection.
	if err := validateBet(bet); err != nil {
		return RouletteResult{}, fmt.Errorf("roulette spin %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	sel, err := ParseRouletteBet(sel.Type, sel.Value())
	if err != nil {
		return RouletteResult{}, fmt.Errorf("roulette spin %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}

	settings, err := s.Settings(ctx, channelTwitchID)
	if err != nil {
		return RouletteResult{}, err
	}

	displayName := strings.TrimSpace(chatterDisplayName)
	if displayName == "" {
		displayName = chatterLogin
	}
	base := RouletteResult{
		Bet:          bet,
		Selection:    sel,
		UnitName:     settings.UnitName,
		DisplayName:  displayName,
		RefillAmount: DefaultRefill,
	}

	if !settings.SlotsEnabled {
		// No spin, no debit, no lazy grant: a disabled channel touches nothing.
		base.Status = StatusDisabled
		base.CreatedAt = s.now().UTC()
		return base, nil
	}

	var result RouletteResult
	err = s.store.InTx(ctx, func(tx Tx) error {
		// Reset per attempt: the store may retry fn.
		result = base

		balance, err := ensureAndLock(tx, channelTwitchID, chatterTwitchID, chatterLogin, settings.StartBalance)
		if err != nil {
			return err
		}

		// Checked against the locked balance, so concurrent spins by one
		// chatter can never spend the same coins twice.
		if balance < bet {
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
			Reason:          ReasonRouletteBet,
			SpinID:          &spinID,
		}); err != nil {
			return err
		}

		pocket := s.roller.Intn(RoulettePockets)
		win := sel.Wins(pocket)
		var payout int64
		if win {
			payout = RoulettePayout(bet, sel)
			credited := saturatingAdd(balance, payout)
			// The delta is what was actually credited, so the ledger always
			// sums to the balance even in the saturating case.
			delta := credited - balance
			balance = credited
			if err := tx.AppendLedger(LedgerEntry{
				ChannelTwitchID: channelTwitchID,
				ChatterTwitchID: chatterTwitchID,
				Delta:           delta,
				BalanceAfter:    balance,
				Reason:          ReasonRouletteWin,
				SpinID:          &spinID,
			}); err != nil {
				return err
			}
		}

		if err := tx.SetBalance(channelTwitchID, chatterTwitchID, chatterLogin, balance); err != nil {
			return err
		}

		result.SpinID = spinID
		result.Status = RouletteResultLoss
		if win {
			result.Status = RouletteResultWin
		}
		result.Pocket = pocket
		result.Color = RoulettePocketColor(pocket)
		result.Payout = payout
		result.NewBalance = balance
		result.CreatedAt = s.now().UTC()
		return nil
	})
	if err != nil {
		return RouletteResult{}, fmt.Errorf("roulette spin %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return result, nil
}
