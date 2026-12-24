package bitsgoals

import (
	"fmt"
	"strings"
)

// AnonymousChatterID is the chatter id an anonymous Bits event is counted
// under. Anonymous cheers carry no user at all, but their Bits are real and
// the goal is a group goal, so they count; they are pooled under this one id.
// It is not numeric, so it can never collide with a Twitch user id. Anything
// that lists contributors (TopContributors) sees it as one row with an empty
// login and Contributor.Anonymous set; Contributor.DisplayName labels it
// AnonymousDisplayName.
const AnonymousChatterID = "anonymous"

// BitsEvent is one Bits event from any source, as the goal counts it.
type BitsEvent struct {
	// Source is SourceCheer, SourcePowerUp or SourceExtension.
	Source string
	// EventID is the source's own idempotency id: the EventSub message id for
	// cheers and power-ups, the Bits transaction id for extension purchases.
	EventID string
	// ChatterTwitchID is empty for an anonymous event.
	ChatterTwitchID string
	ChatterLogin    string
	Bits            int64
}

// SourceEventID is the contribution idempotency key for an event:
// "<source>:<event id>", e.g. "cheer:<message id>". The raw ids come from
// different Twitch systems (EventSub message ids vs Bits transaction ids) and
// bits_goal_contribution.source_event_id is unique across all sources, so the
// prefix rules out a cross-source collision instead of assuming one is
// impossible. A given event always maps to the same key, so a redelivery is
// still a replay.
func SourceEventID(source, eventID string) string {
	return source + ":" + eventID
}

// CountBits counts ev toward the channel's active goal, inside tx (the caller's
// transaction, so the count commits or rolls back with the event itself).
//
// It is a no-op (Counted false, nil error) when:
//   - ev.Bits <= 0: there is nothing to add;
//   - the channel has no active goal;
//   - the streamer switched the Bits goal off: the goal and its progress stay
//     as they are, and Bits sent while it is off are not counted later.
//
// An anonymous event (no chatter id) counts under AnonymousChatterID. A replay
// of an already counted event returns Counted false (see AddContribution).
func CountBits(tx Tx, channelTwitchID string, ev BitsEvent) (AddResult, error) {
	if ev.Bits <= 0 {
		return AddResult{}, nil
	}
	if strings.TrimSpace(ev.EventID) == "" {
		return AddResult{}, invalid("bits event has no event id")
	}
	goal, found, err := tx.GetActive(channelTwitchID)
	if err != nil {
		return AddResult{}, err
	}
	if !found {
		return AddResult{}, nil
	}
	enabled, err := tx.Enabled(channelTwitchID)
	if err != nil {
		return AddResult{}, err
	}
	if !enabled {
		return AddResult{}, nil
	}
	chatterID, login := ev.ChatterTwitchID, ev.ChatterLogin
	if chatterID == "" {
		chatterID, login = AnonymousChatterID, ""
	}
	res, err := tx.AddContribution(Contribution{
		GoalID:          goal.ID,
		SourceEventID:   SourceEventID(ev.Source, ev.EventID),
		ChatterTwitchID: chatterID,
		ChatterLogin:    login,
		Bits:            ev.Bits,
		Source:          ev.Source,
	})
	if err != nil {
		return AddResult{}, fmt.Errorf("count %s bits for %s: %w", ev.Source, channelTwitchID, err)
	}
	return res, nil
}
