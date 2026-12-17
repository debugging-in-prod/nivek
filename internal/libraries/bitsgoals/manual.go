package bitsgoals

import (
	"fmt"
	"strings"
)

// Manual adds: the broadcaster's "!goal add <bits>" test command.
//
// A manual add moves the active goal exactly like real Bits: it is one
// contribution row counted by Tx.AddContribution (row lock, replay-once,
// unlock-once), so the goal's contribution rows still sum to its current and
// the overlay sees the same "goal" / "goal_unlocked" events. What marks it as
// a manual adjustment, without a schema change:
//
//   - chatter_twitch_id is ManualChatterID. It is not numeric, so it can never
//     be a real Twitch user (same idea as AnonymousChatterID), and
//     TopContributors leaves it out: a test add never shows up in the !goal
//     "Top:" list, the dashboard, or goal_unlocked's top_contributor
//     thank-you.
//   - source_event_id is "manual:<chat message id>" (ManualSourcePrefix), so
//     the row is recognisable and a redelivered chat message counts once.
//   - source is ManualSource ("cheer"). The bits_goal_contribution CHECK only
//     allows cheer / power_up / extension, and widening it would mean dropping
//     and re-adding a constraint in prod; the chatter id and event id prefix
//     already identify the row, so the source column is left as is.
//     Consequence: anything that counts, sums or groups contributions by
//     source must exclude chatter_twitch_id = ManualChatterID, or test Bits
//     show up as cheers (noted on the Source* constants and on the table in
//     database/init.sql and prod-apply-bits-goals.sql).
const (
	// ManualChatterID is the chatter id every manual add is counted under.
	ManualChatterID = "manual"
	// ManualSourcePrefix namespaces a manual add's source_event_id.
	ManualSourcePrefix = "manual"
	// ManualSource is the source column value stored for a manual add (see
	// above for why it is not a new value).
	ManualSource = SourceCheer
	// MaxManualAdd caps one manual add. It equals MaxTarget, the largest goal
	// a channel can set, so one add can always complete any goal, and
	// current + add stays far from int64 overflow (like MaxBits).
	MaxManualAdd = MaxTarget
)

// Outcomes of POST /bot/goal/add.
const (
	// AddStatusAdded: the Bits were counted. Goal is the goal after the add
	// (status "unlocked" if this add reached the target).
	AddStatusAdded = "added"
	// AddStatusNone: the channel has no active goal; nothing was counted.
	AddStatusNone = "none"
	// AddStatusDuplicate: this chat message was already counted (a
	// redelivery); nothing changed. Goal is a goal's current state, which may
	// be unlocked or cancelled by now: the bot stays silent either way.
	AddStatusDuplicate = "duplicate"
)

// AddRequest is the body of POST /bot/goal/add. MessageID is the Twitch chat
// message id of the "!goal add" message, the idempotency key.
type AddRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
	Bits            int64  `json:"bits"`
	MessageID       string `json:"message_id"`
}

// AddResponse is the body of POST /bot/goal/add. Goal is nil for "none".
// Unlocked is true only for the one add that unlocked the goal.
type AddResponse struct {
	Status   string `json:"status"`
	Goal     *Goal  `json:"goal"`
	Unlocked bool   `json:"unlocked"`
}

// ManualSourceEventID is the contribution idempotency key of a manual add.
func ManualSourceEventID(messageID string) string {
	return ManualSourcePrefix + ":" + messageID
}

// ValidateAddRequest checks a manual add request (ErrInvalid-wrapped). The
// bot checks the amount before calling core-api and core-api checks the
// whole request again, so both sides apply one rule.
func ValidateAddRequest(req AddRequest) error {
	if err := validateChannel(req.ChannelTwitchID); err != nil {
		return err
	}
	if req.Bits <= 0 || req.Bits > MaxManualAdd {
		return invalid("bits must be 1-%d", MaxManualAdd)
	}
	id := strings.TrimSpace(req.MessageID)
	if id == "" || id != req.MessageID || len(ManualSourceEventID(id)) > MaxSourceEventIDLen {
		return invalid("message id must be 1-%d bytes with no surrounding space", MaxSourceEventIDLen-len(ManualSourcePrefix)-1)
	}
	return nil
}

// AddManual counts a manual add toward the channel's active goal inside tx,
// through the same Tx.AddContribution as CountBits.
//
// A redelivery of an already counted message returns Counted false and a goal
// state, never an error, whatever has happened to the goal since: while the
// goal is active AddContribution's ON CONFLICT reports it, and once the goal
// has unlocked or been cancelled (so there is no active goal, or the goal
// ended before the row lock) Tx.CountedGoal finds the recorded
// "manual:<message id>" row and the goal it counted toward is returned. Only
// a message that was never counted gets ErrNoActiveGoal when the channel has
// no active goal (including one that ended between the lookup and the row
// lock).
func AddManual(tx Tx, req AddRequest) (AddResult, error) {
	if err := ValidateAddRequest(req); err != nil {
		return AddResult{}, err
	}
	goal, found, err := tx.GetActive(req.ChannelTwitchID)
	if err != nil {
		return AddResult{}, err
	}
	if !found {
		return manualNotCounted(tx, req)
	}
	res, err := tx.AddContribution(Contribution{
		GoalID:          goal.ID,
		SourceEventID:   ManualSourceEventID(req.MessageID),
		ChatterTwitchID: ManualChatterID,
		Bits:            req.Bits,
		Source:          ManualSource,
	})
	if err != nil {
		return AddResult{}, fmt.Errorf("manual add for %s: %w", req.ChannelTwitchID, err)
	}
	if !res.Counted && res.Goal.Status != StatusActive {
		return manualNotCounted(tx, req)
	}
	return res, nil
}

// manualNotCounted is AddManual's outcome when the add could not count
// because the channel has no active goal: a replay of a message already
// counted toward one of the channel's goals (any status) is Counted false
// with that goal's current state; anything else is ErrNoActiveGoal. It runs
// in the same transaction as the lookup / row lock that found no active goal.
func manualNotCounted(tx Tx, req AddRequest) (AddResult, error) {
	counted, found, err := tx.CountedGoal(req.ChannelTwitchID, ManualSourceEventID(req.MessageID))
	if err != nil {
		return AddResult{}, fmt.Errorf("manual add for %s: %w", req.ChannelTwitchID, err)
	}
	if found {
		return AddResult{Goal: counted}, nil
	}
	return AddResult{}, fmt.Errorf("manual add for %s: %w", req.ChannelTwitchID, ErrNoActiveGoal)
}
