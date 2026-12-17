// Package bitsgoals stores group Bits goals: a channel sets one target, every
// Bits event in the channel adds to it, and the goal unlocks once when the
// total reaches the target.
//
// B1 added the storage; B2 (CountBits, ingest.go) counts every newly ingested
// cheer, power-up and Bits extension purchase inside the overlay relay's
// ingest transaction (overlayrelay.GoalEffect). B3 adds the request/response
// types and input rules for the !goal chat builtin (create / show / cancel),
// served by core-api's /bot/goal endpoints. AddManual (manual.go) is the
// broadcaster's "!goal add" test add: an ordinary contribution under the
// reserved ManualChatterID, which TopContributors leaves out.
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
//
// SourceCheer is not only real cheers: manual "!goal add" test adds are
// stored with source SourceCheer (ManualSource) under the reserved chatter id
// ManualChatterID. Any count, sum or grouping of contributions by source (per
// source stats, a cheers total) must exclude chatter_twitch_id =
// ManualChatterID, or test Bits are reported as cheers. See manual.go.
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
	// Source is one of the Source* constants. A manual add uses SourceCheer
	// with ChatterTwitchID ManualChatterID, so source alone does not mean
	// real Bits (see the Source* constants).
	Source string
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

// AnonymousDisplayName is how an anonymous contributor (AnonymousChatterID) is
// labelled in a list of contributors. It is a label, not a login: anonymous
// Bits have no user behind them.
const AnonymousDisplayName = "Anonymous"

// ChatTopContributors is how many contributors the !goal status line shows.
const ChatTopContributors = 3

// Contributor is one chatter's total toward a goal.
type Contributor struct {
	ChatterTwitchID string `json:"chatter_twitch_id"`
	// ChatterLogin is the chatter's most recent login; always empty for the
	// anonymous row.
	ChatterLogin string `json:"chatter_login"`
	Bits         int64  `json:"bits"`
	// Anonymous is true for the pooled anonymous row (AnonymousChatterID).
	// Consumers label it with DisplayName instead of a login.
	Anonymous bool `json:"anonymous"`
}

// DisplayName is the name to show for the contributor: AnonymousDisplayName
// for the anonymous row, otherwise the login (which may be empty if Twitch
// sent none; the caller picks its own placeholder then). It never invents a
// login.
func (c Contributor) DisplayName() string {
	if c.Anonymous || c.ChatterTwitchID == AnonymousChatterID {
		return AnonymousDisplayName
	}
	return c.ChatterLogin
}

// newContributor builds a Contributor from a TopContributors row, flagging the
// anonymous pool.
func newContributor(chatterTwitchID, chatterLogin string, bits int64) Contributor {
	anon := chatterTwitchID == AnonymousChatterID
	if anon {
		chatterLogin = ""
	}
	return Contributor{ChatterTwitchID: chatterTwitchID, ChatterLogin: chatterLogin, Bits: bits, Anonymous: anon}
}

// Chat-command API (bot <-> core-api, the !goal builtin). The bot never talks
// to Postgres; these are the bodies of the signed /bot/goal endpoints.

// StatusResponse is the body of GET /bot/goal. Goal is the channel's active
// goal, else one that unlocked within the display window, else nil. Top holds
// up to ChatTopContributors contributors of an active goal (empty otherwise).
type StatusResponse struct {
	Goal *Goal         `json:"goal"`
	Top  []Contributor `json:"top"`
}

// CreateRequest is the body of POST /bot/goal.
type CreateRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
	Target          int64  `json:"target"`
	EffectKey       string `json:"effect_key"`
	Title           string `json:"title"`
}

// Outcomes of POST /bot/goal and POST /bot/goal/cancel. A refused request
// (already active / nothing to cancel) is a 200 with its outcome, not an
// error, so the bot can say why (same pattern as commands.ChatManageResult).
const (
	CreateStatusCreated = "created"
	CreateStatusExists  = "exists"
	CancelStatusDone    = "cancelled"
	CancelStatusNone    = "none"
)

// CreateResponse is the body of POST /bot/goal. Goal is the new goal for
// "created", and the goal already active for "exists" (nil if it ended in the
// meantime).
type CreateResponse struct {
	Status string `json:"status"`
	Goal   *Goal  `json:"goal"`
}

// CancelRequest is the body of POST /bot/goal/cancel.
type CancelRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
}

// CancelResponse is the body of POST /bot/goal/cancel. Goal is the cancelled
// goal for "cancelled", nil for "none".
type CancelResponse struct {
	Status string `json:"status"`
	Goal   *Goal  `json:"goal"`
}
