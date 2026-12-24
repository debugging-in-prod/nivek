// Package activity holds the per-channel On/Off switches for the bot
// activities that have a dashboard panel (AutoShout, !dad, !fish, !stalk and
// the Bits goal). Off pauses the activity in that channel; it never touches
// the activity's own data.
//
// Each switch has exactly one home:
//
//   - an activity driven by a builtin command uses that command's
//     nivek.channel_command_settings.enabled override, the same value the
//     dashboard's Command Settings panel edits, so the two can't disagree;
//   - AutoShout has no command, so it uses nivek.channel_activity_settings.
//
// A channel with nothing saved is On for every activity.
package activity

import "errors"

// TableChannelActivitySettings holds the switches of activities that have no
// command. One row per channel; no row means every column's default (on).
const TableChannelActivitySettings = "channel_activity_settings"

// Key identifies an activity in the API (/channel/activities/:key).
type Key string

const (
	AutoShout Key = "autoshout"
	Dad       Key = "dad"
	Fishing   Key = "fishing"
	Stalk     Key = "stalk"
	BitsGoal  Key = "goal"
)

// commandTriggers maps each command-driven activity to its global builtin.
var commandTriggers = map[Key]string{
	Dad:      "!dad",
	Fishing:  "!fish",
	Stalk:    "!stalk",
	BitsGoal: "!goal",
}

var (
	// ErrUnknown: no such activity key.
	ErrUnknown = errors.New("unknown activity")
	// ErrUnavailable: the activity's command isn't seeded in this database.
	ErrUnavailable = errors.New("activity is not available")
)

// States is the On/Off state of activities. A key that is missing is On.
type States map[Key]bool

// Enabled reports whether key is on; anything not known to be off is on.
func (s States) Enabled(key Key) bool {
	enabled, ok := s[key]
	return !ok || enabled
}

// StatesResponse is the body of GET /channel/activities and GET
// /bot/activities/:bid.
type StatesResponse struct {
	Activities States `json:"activities"`
}

// Trigger returns the builtin command that drives key; ok is false for an
// activity without one.
func Trigger(key Key) (trigger string, ok bool) {
	trigger, ok = commandTriggers[key]
	return trigger, ok
}

// KeyForTrigger returns the activity a builtin trigger belongs to.
func KeyForTrigger(trigger string) (Key, bool) {
	for key, t := range commandTriggers {
		if t == trigger {
			return key, true
		}
	}
	return "", false
}

// defaultStates is every activity, on.
func defaultStates() States {
	states := States{AutoShout: true}
	for key := range commandTriggers {
		states[key] = true
	}
	return states
}
