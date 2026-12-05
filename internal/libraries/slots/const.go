// Package slots is the per-channel bonus currency and the chat slot machine
// built on it.
//
// Every channel has its own currency (named per channel, "coins" by default)
// and its own balances: a balance is keyed by (channel, chatter) and is never
// shared across channels. Twitch cannot grant channel points, which is why
// this is a separate nivek-owned currency.
//
// The outcome of a spin is decided here, server-side, by one 1-in-N roll. The
// reel symbols are cosmetic and derived after the outcome is known; the overlay
// only animates the result it is told.
package slots

import (
	"time"
)

const (
	TableBalance  = "channel_currency_balance"
	TableLedger   = "channel_currency_ledger"
	TableSettings = "channel_currency_settings"
)

// Defaults apply when a channel has no nivek.channel_currency_settings row
// (the normal case) and replace any out-of-range stored value.
const (
	DefaultUnitName     = "coins"
	DefaultStartBalance = int64(100)
	DefaultBet          = int64(10)
	// DefaultOdds is N in "a spin wins 1 time in N".
	DefaultOdds   = 20
	DefaultPayout = int64(200)
)

const (
	// MinOdds is the smallest allowed N in 1-in-N. N=1 would make every spin a
	// win; the DB CHECK enforces the same floor.
	MinOdds = 2
	// MaxAmount caps every configured amount (start balance, bet, payout) so a
	// fat-fingered settings row cannot push balances toward int64 overflow.
	MaxAmount = int64(1_000_000_000_000)
	// MaxUnitNameLen bounds the currency name, which is formatted into chat
	// replies and the overlay payload.
	MaxUnitNameLen = 32

	// MaxIDLen and MaxLoginLen match the VARCHAR widths of the balance table
	// (and of Twitch ids/logins). MaxDisplayNameLen bounds the display name,
	// which only travels in the response and overlay payload.
	MaxIDLen          = 64
	MaxLoginLen       = 50
	MaxDisplayNameLen = 100
)

// Spin statuses. Only win and lose are spins; the other two debit nothing and
// emit no overlay event.
const (
	StatusWin               = "win"
	StatusLose              = "lose"
	StatusInsufficientFunds = "insufficient_funds"
	StatusDisabled          = "disabled"
)

// Ledger reasons.
const (
	ReasonStartGrant = "start_grant"
	ReasonSlotsBet   = "slots_bet"
	ReasonSlotsWin   = "slots_win"
)

// Reel symbol ids. Stable lowercase strings: the overlay maps them to art, so
// renaming one is a breaking change to the overlay payload contract.
const (
	SymbolCherry = "cherry"
	SymbolLemon  = "lemon"
	SymbolBell   = "bell"
	SymbolStar   = "star"
	SymbolSeven  = "seven"
	SymbolBar    = "bar"
)

// Symbols is the fixed reel set, in a stable order (the injected Roller picks
// by index, so tests depend on it).
var Symbols = []string{SymbolCherry, SymbolLemon, SymbolBell, SymbolStar, SymbolSeven, SymbolBar}

// Settings is one channel's resolved slots configuration.
type Settings struct {
	UnitName     string `db:"unit_name" json:"unit_name"`
	StartBalance int64  `db:"start_balance" json:"start_balance"`
	SlotsBet     int64  `db:"slots_bet" json:"slots_bet"`
	SlotsOdds    int    `db:"slots_odds" json:"slots_odds"`
	SlotsPayout  int64  `db:"slots_payout" json:"slots_payout"`
	SlotsEnabled bool   `db:"slots_enabled" json:"slots_enabled"`
}

// DefaultSettings is what a channel with no settings row gets.
func DefaultSettings() Settings {
	return Settings{
		UnitName:     DefaultUnitName,
		StartBalance: DefaultStartBalance,
		SlotsBet:     DefaultBet,
		SlotsOdds:    DefaultOdds,
		SlotsPayout:  DefaultPayout,
		SlotsEnabled: true,
	}
}

// LedgerEntry is one append-only audit row. Delta is signed; BalanceAfter is
// the balance once Delta is applied.
type LedgerEntry struct {
	ChannelTwitchID string
	ChatterTwitchID string
	Delta           int64
	BalanceAfter    int64
	Reason          string
	SpinID          *string
}

// SpinResult is the outcome of one !slots. For StatusInsufficientFunds and
// StatusDisabled, SpinID is empty, Symbols is zero, Payout is 0 and NewBalance
// is the unchanged balance (0 when disabled: no balance is read).
type SpinResult struct {
	SpinID      string
	Status      string
	Symbols     [3]string
	Bet         int64
	Payout      int64 // gross payout credited on a win; 0 otherwise
	NewBalance  int64
	UnitName    string
	DisplayName string
	CreatedAt   time.Time
}

// IsSpin reports whether the result was an actual spin (win or lose), i.e.
// whether the bet was taken and an overlay event should be emitted.
func (r SpinResult) IsSpin() bool {
	return r.Status == StatusWin || r.Status == StatusLose
}

// BalanceResult is a chatter's balance in one channel.
type BalanceResult struct {
	Balance  int64
	UnitName string
}

// Wire types shared by the core-api bot endpoints and api.CoreAPIClient.

// SpinRequest is the body of POST /bot/slots/spin.
type SpinRequest struct {
	ChannelTwitchID    string `json:"channel_twitch_id"`
	ChannelLogin       string `json:"channel_login"`
	ChatterTwitchID    string `json:"chatter_twitch_id"`
	ChatterLogin       string `json:"chatter_login"`
	ChatterDisplayName string `json:"chatter_display_name"`
}

// SpinResponse is the response of POST /bot/slots/spin.
type SpinResponse struct {
	Status     string   `json:"status"`
	Symbols    []string `json:"symbols"`
	Bet        int64    `json:"bet"`
	Payout     int64    `json:"payout"`
	NewBalance int64    `json:"new_balance"`
	UnitName   string   `json:"unit_name"`
	SpinID     string   `json:"spin_id"`
}

// BalanceRequest is the body of POST /bot/balance.
type BalanceRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
	ChatterTwitchID string `json:"chatter_twitch_id"`
	ChatterLogin    string `json:"chatter_login"`
}

// BalanceResponse is the response of POST /bot/balance.
type BalanceResponse struct {
	Balance  int64  `json:"balance"`
	UnitName string `json:"unit_name"`
}
