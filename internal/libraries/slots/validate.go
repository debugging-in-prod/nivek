package slots

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// ErrInvalidRequest is wrapped by ValidateSpinRequest, ValidateBalanceRequest,
// ValidateRefillRequest and a Spin with an out-of-range bet; the message after
// it is safe to return to the bot in a 400 body.
var ErrInvalidRequest = errors.New("invalid request")

// ResolveSettings turns a stored settings row (or none) into the settings a
// spin uses. The DB has CHECK constraints for the same ranges; this is the
// defensive second copy so a bad row can never produce a free or negative bet,
// a guaranteed win, or an overflow-sized amount.
func ResolveSettings(row Settings, found bool) Settings {
	if !found {
		return DefaultSettings()
	}
	out := row

	out.UnitName = cleanUnitName(out.UnitName)
	if out.UnitName == "" {
		out.UnitName = DefaultUnitName
	}
	if utf8.RuneCountInString(out.UnitName) > MaxUnitNameLen {
		out.UnitName = string([]rune(out.UnitName)[:MaxUnitNameLen])
	}

	if out.StartBalance < 0 {
		out.StartBalance = 0
	}
	if out.StartBalance > MaxAmount {
		out.StartBalance = MaxAmount
	}
	if out.SlotsBet <= 0 {
		out.SlotsBet = DefaultBet
	}
	if out.SlotsBet > MaxAmount {
		out.SlotsBet = MaxAmount
	}
	if out.SlotsOdds < MinOdds {
		out.SlotsOdds = DefaultOdds
	}
	if out.SlotsOdds > MaxOdds {
		// Only reachable by a hand-edited row: the dashboard refuses it. Capping
		// keeps what !slots applies equal to what the dashboard shows and can
		// save back.
		out.SlotsOdds = MaxOdds
	}
	if out.SlotsPayout < 0 {
		out.SlotsPayout = 0
	}
	if out.SlotsPayout > MaxAmount {
		out.SlotsPayout = MaxAmount
	}
	return out
}

// ValidateSpinRequest checks the identity fields of a spin. Ids and the login
// are required (the balance row is keyed by ids; the login is stored for
// readability); the display name is optional and falls back to the login.
func ValidateSpinRequest(r SpinRequest) error {
	if err := validateIdentity(r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin); err != nil {
		return err
	}
	if utf8.RuneCountInString(r.ChatterDisplayName) > MaxDisplayNameLen {
		return invalid("chatter_display_name too long")
	}
	if len(r.ChannelLogin) > MaxLoginLen {
		return invalid("channel_login too long")
	}
	if r.Bet != nil {
		if err := validateBet(*r.Bet); err != nil {
			return err
		}
	}
	return nil
}

// ValidateBalanceRequest checks the identity fields of a balance read.
func ValidateBalanceRequest(r BalanceRequest) error {
	return validateIdentity(r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin)
}

// ValidateRefillRequest checks the identity fields of a refill.
func ValidateRefillRequest(r RefillRequest) error {
	return validateIdentity(r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin)
}

// ValidateChannelID checks the channel id of a leaderboard read.
func ValidateChannelID(channelTwitchID string) error {
	switch {
	case strings.TrimSpace(channelTwitchID) == "":
		return invalid("channel_twitch_id required")
	case len(channelTwitchID) > MaxIDLen:
		return invalid("channel_twitch_id too long")
	}
	return nil
}

// validateBet checks an explicit custom bet: 1..MaxAmount. Whether the chatter
// can afford it is decided inside the spin transaction, not here.
func validateBet(bet int64) error {
	if bet < 1 || bet > MaxAmount {
		return invalid("bet out of range")
	}
	return nil
}

func validateIdentity(channelID, chatterID, chatterLogin string) error {
	switch {
	case strings.TrimSpace(channelID) == "":
		return invalid("channel_twitch_id required")
	case strings.TrimSpace(chatterID) == "":
		return invalid("chatter_twitch_id required")
	case strings.TrimSpace(chatterLogin) == "":
		return invalid("chatter_login required")
	case len(channelID) > MaxIDLen:
		return invalid("channel_twitch_id too long")
	case len(chatterID) > MaxIDLen:
		return invalid("chatter_twitch_id too long")
	case len(chatterLogin) > MaxLoginLen:
		return invalid("chatter_login too long")
	}
	return nil
}

type invalidError string

func (e invalidError) Error() string { return string(e) }
func (e invalidError) Unwrap() error { return ErrInvalidRequest }

func invalid(msg string) error { return invalidError(msg) }
