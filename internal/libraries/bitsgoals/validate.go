package bitsgoals

import (
	"errors"
	"fmt"
	"strings"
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
