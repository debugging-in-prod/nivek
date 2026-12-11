package bitsgoals

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrActiveGoalExists: the channel already has an active goal.
	ErrActiveGoalExists = errors.New("channel already has an active bits goal")
	// ErrNoActiveGoal: the channel has no active goal to cancel.
	ErrNoActiveGoal = errors.New("channel has no active bits goal")
	// ErrGoalNotFound: no goal has the given id.
	ErrGoalNotFound = errors.New("bits goal not found")
	// ErrInvalid wraps every validation failure, so callers can map it to a
	// 4xx with errors.Is.
	ErrInvalid = errors.New("invalid bits goal input")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func validateChannel(channelTwitchID string) error {
	if channelTwitchID == "" || len(channelTwitchID) > MaxIDLen {
		return invalid("channel id must be 1-%d bytes", MaxIDLen)
	}
	return nil
}

// ValidateChannelID checks a channel id from a request (ErrInvalid-wrapped).
func ValidateChannelID(channelTwitchID string) error {
	return validateChannel(channelTwitchID)
}

// NormalizeEffectKey applies the chat command's effect key rule: one token,
// lowercased, 1-MaxEffectKeyLen bytes of [a-z0-9_-]. The store itself accepts
// any key (and an empty one); this stricter rule is for goals created from
// chat, where the key is typed by a mod and later mapped to an overlay effect.
func NormalizeEffectKey(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > MaxEffectKeyLen {
		return "", invalid("effect must be 1-%d characters", MaxEffectKeyLen)
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return "", invalid("effect may only use a-z, 0-9, _ and -")
		}
	}
	return s, nil
}

// NormalizeTitle cleans a goal title typed in chat: control characters become
// spaces, whitespace runs collapse to one space, and the result is trimmed. It
// must then be 1-MaxTitleLen runes.
func NormalizeTitle(s string) (string, error) {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || utf8.RuneCountInString(s) > MaxTitleLen {
		return "", invalid("title must be 1-%d characters", MaxTitleLen)
	}
	return s, nil
}

// NormalizeCreateRequest validates a !goal create request and returns it
// cleaned (title and effect key normalised). Every failure wraps ErrInvalid.
// The bot runs it before calling core-api and core-api runs it again, so both
// sides apply one rule.
func NormalizeCreateRequest(req CreateRequest) (CreateRequest, error) {
	if err := validateChannel(req.ChannelTwitchID); err != nil {
		return CreateRequest{}, err
	}
	if req.Target <= 0 || req.Target > MaxTarget {
		return CreateRequest{}, invalid("target must be 1-%d", MaxTarget)
	}
	key, err := NormalizeEffectKey(req.EffectKey)
	if err != nil {
		return CreateRequest{}, err
	}
	title, err := NormalizeTitle(req.Title)
	if err != nil {
		return CreateRequest{}, err
	}
	return CreateRequest{ChannelTwitchID: req.ChannelTwitchID, Target: req.Target, EffectKey: key, Title: title}, nil
}

// validateGoal checks CreateGoal's input. title is expected already trimmed.
func validateGoal(channelTwitchID, title string, target int64, effectKey string) error {
	if err := validateChannel(channelTwitchID); err != nil {
		return err
	}
	if title == "" || utf8.RuneCountInString(title) > MaxTitleLen {
		return invalid("title must be 1-%d characters", MaxTitleLen)
	}
	if target <= 0 || target > MaxTarget {
		return invalid("target must be 1-%d", MaxTarget)
	}
	if len(effectKey) > MaxEffectKeyLen {
		return invalid("effect key must be at most %d bytes", MaxEffectKeyLen)
	}
	return nil
}

// ValidSource reports whether s is one of the contribution sources.
func ValidSource(s string) bool {
	switch s {
	case SourceCheer, SourcePowerUp, SourceExtension:
		return true
	}
	return false
}

func validateContribution(c Contribution) error {
	if c.GoalID <= 0 {
		return invalid("goal id must be positive")
	}
	if strings.TrimSpace(c.SourceEventID) == "" || len(c.SourceEventID) > MaxSourceEventIDLen {
		return invalid("source event id must be 1-%d bytes", MaxSourceEventIDLen)
	}
	if c.ChatterTwitchID == "" || len(c.ChatterTwitchID) > MaxIDLen {
		return invalid("chatter id must be 1-%d bytes", MaxIDLen)
	}
	if len(c.ChatterLogin) > MaxLoginLen {
		return invalid("chatter login must be at most %d bytes", MaxLoginLen)
	}
	if c.Bits <= 0 || c.Bits > MaxBits {
		return invalid("bits must be 1-%d", MaxBits)
	}
	if !ValidSource(c.Source) {
		return invalid("source %q is not one of cheer, power_up, extension", c.Source)
	}
	return nil
}
