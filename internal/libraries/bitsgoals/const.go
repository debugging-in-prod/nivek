// Package bitsgoals stores group Bits goals: a channel sets one target, every
// Bits event in the channel adds to it, and the goal unlocks once when the
// total reaches the target.
//
// B1 added the storage; B2 (CountBits, ingest.go) counts every newly ingested
// cheer, power-up and Bits extension purchase inside the overlay relay's
// ingest transaction (overlayrelay.GoalEffect). There is no chat command yet.
//
// Rules the store enforces:
//   - At most one active goal per channel (partial unique index on
//     nivek.bits_goal). Unlocked and cancelled goals are terminal history.
//   - A contribution counts at most once per source event id, so Twitch
//     redeliveries and replays are harmless.
//   - Progress only grows, and only while the goal is active. The
//     contribution that brings current to or past the target unlocks the goal,
//     exactly once; there is no re-arm.
package bitsgoals

import "time"

const (
	TableGoal         = "bits_goal"
	TableContribution = "bits_goal_contribution"
)

// Goal statuses. active -> unlocked and active -> cancelled are the only
// transitions; both end states are terminal.
const (
	StatusActive    = "active"
	StatusUnlocked  = "unlocked"
	StatusCancelled = "cancelled"
)

// Contribution sources: where the Bits came from. The DB CHECK on
// bits_goal_contribution.source allows exactly these.
const (
	SourceCheer     = "cheer"
	SourcePowerUp   = "power_up"
	SourceExtension = "extension"
)

const (
	// MaxIDLen and MaxLoginLen match the VARCHAR widths of the tables (and of
	// Twitch ids/logins).
	MaxIDLen    = 64
	MaxLoginLen = 50
	// MaxTitleLen bounds the goal title (runes). It will be shown in chat and
	// on the overlay, so it stays well under a chat line.
	MaxTitleLen = 100
	// MaxEffectKeyLen bounds the effect key, an identifier the overlay maps to
	// an effect.
	MaxEffectKeyLen = 64
	// MaxSourceEventIDLen bounds the idempotency key (Twitch message ids and
	// transaction ids are far shorter).
	MaxSourceEventIDLen = 255
	// MaxTarget caps a goal's target, and MaxBits one contribution, so
	// current + bits can never approach int64 overflow.
	MaxTarget = int64(1_000_000_000)
	MaxBits   = int64(1_000_000_000)
)

// Goal is one row of nivek.bits_goal.
type Goal struct {
	ID              int64      `json:"id"`
	ChannelTwitchID string     `json:"channel_twitch_id"`
	Title           string     `json:"title"`
	Target          int64      `json:"target"`
	EffectKey       string     `json:"effect_key"`
	Status          string     `json:"status"`
	Current         int64      `json:"current"`
	CreatedAt       time.Time  `json:"created_at"`
	UnlockedAt      *time.Time `json:"unlocked_at,omitempty"`
}

// Contribution is one Bits event to count toward a goal.
type Contribution struct {
	GoalID int64
	// SourceEventID is the idempotency key: the Twitch event/message id (or
	// the extension transaction id). Globally unique across goals.
	SourceEventID   string
	ChatterTwitchID string
	ChatterLogin    string
	Bits            int64
	Source          string
}

// AddResult is the outcome of Tx.AddContribution.
type AddResult struct {
	// Goal is the goal's state after the call (unchanged when Counted is
	// false).
	Goal Goal
	// Counted is true only when this call recorded the contribution and added
	// its Bits to the goal.
	Counted bool
	// JustUnlocked is true only for the one contribution that moved the goal
	// from active to unlocked.
	JustUnlocked bool
}

// Contributor is one chatter's total toward a goal.
type Contributor struct {
	ChatterTwitchID string `json:"chatter_twitch_id"`
	ChatterLogin    string `json:"chatter_login"`
	Bits            int64  `json:"bits"`
}
