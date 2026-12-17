package overlayrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/upper/db/v4"
)

// newGoalTx wraps the ingest transaction for the goal store. A var so tests
// can inject a goal store that fails inside the real transaction.
var newGoalTx = bitsgoals.NewTx

// CountsTowardGoal reports whether events of kind carry Bits that count
// toward a group Bits goal. Each Bits source has exactly one counting point:
// its own ingest, keyed by its own dedupe id (see BitsEventOf).
func CountsTowardGoal(kind Kind) bool {
	switch kind {
	case KindCheer, KindPowerUp, KindExtension:
		return true
	}
	return false
}

// BitsEventOf maps a stored Bits event to what the goal counts. ok is false
// for kinds that carry no Bits.
//
// EventID is the event's dedupe id in the relay log (overlay_event's
// twitch_message_id): the EventSub message id for cheer and power_up, the Bits
// transaction id for extension. bitsgoals namespaces it by source.
//
// An anonymous cheer counts with no chatter identity, even if Twitch sent
// one, so anonymity is kept (bitsgoals pools it under AnonymousChatterID).
// An extension purchase names the purchaser only by id; its login stays empty.
func BitsEventOf(event Event) (ev bitsgoals.BitsEvent, ok bool, err error) {
	ev.EventID = event.TwitchMessageId
	switch event.Kind {
	case KindCheer:
		var p CheerPayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return bitsgoals.BitsEvent{}, false, fmt.Errorf("decode cheer payload: %w", err)
		}
		ev.Source, ev.Bits = bitsgoals.SourceCheer, int64(p.Bits)
		if !p.IsAnonymous {
			ev.ChatterTwitchID, ev.ChatterLogin = p.UserID, p.UserLogin
		}
	case KindPowerUp:
		var p PowerUpPayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return bitsgoals.BitsEvent{}, false, fmt.Errorf("decode power-up payload: %w", err)
		}
		ev.Source, ev.Bits = bitsgoals.SourcePowerUp, int64(p.Bits)
		ev.ChatterTwitchID, ev.ChatterLogin = p.UserID, p.UserLogin
	case KindExtension:
		var p ExtensionPayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return bitsgoals.BitsEvent{}, false, fmt.Errorf("decode extension payload: %w", err)
		}
		ev.Source, ev.Bits = bitsgoals.SourceExtension, int64(p.Bits)
		ev.ChatterTwitchID, ev.ChatterLogin = p.UserID, p.UserLogin
	default:
		return bitsgoals.BitsEvent{}, false, nil
	}
	return ev, true, nil
}

// NewGoalPayload is the overlay's view of a goal.
func NewGoalPayload(g bitsgoals.Goal) GoalPayload {
	return GoalPayload{
		ID:        g.ID,
		Title:     g.Title,
		Current:   g.Current,
		Target:    g.Target,
		Status:    g.Status,
		EffectKey: g.EffectKey,
	}
}

// NewGoalUnlockedPayload is the goal_unlocked view of g: its GoalPayload plus
// top as the top contributor, or no top contributor when found is false.
func NewGoalUnlockedPayload(g bitsgoals.Goal, top bitsgoals.Contributor, found bool) GoalUnlockedPayload {
	p := GoalUnlockedPayload{GoalPayload: NewGoalPayload(g)}
	if found {
		p.TopContributor = &GoalContributor{
			Name:      top.DisplayName(),
			Bits:      top.Bits,
			Anonymous: top.Anonymous || top.ChatterTwitchID == bitsgoals.AnonymousChatterID,
		}
	}
	return p
}

// GoalMessageID is the log id of the goal event for g's current progress.
func GoalMessageID(g bitsgoals.Goal) string {
	return GoalMessageIDPrefix + strconv.FormatInt(g.ID, 10) + ":" + strconv.FormatInt(g.Current, 10)
}

// GoalUnlockedMessageID is the log id of g's one unlock event.
func GoalUnlockedMessageID(g bitsgoals.Goal) string {
	return GoalUnlockedMessageIDPrefix + strconv.FormatInt(g.ID, 10)
}

// GoalEffect is the IngestWith effect for a Bits event (cheer, power_up,
// extension) in channelTwitchID: it counts the Bits toward the channel's
// active goal, in the event's transaction (bitsgoals.CountBits).
//
// When the contribution counts and emit is true, it appends a KindGoal event
// with the goal's full state and, for the one contribution that unlocks the
// goal, a KindGoalUnlocked event right after it. Both are appended in the same
// transaction, so they are durable exactly when the contribution is, and the
// caller pushes them after commit. emit is the "broadcaster has an active
// overlay device" gate; without it the goal is still counted but nothing is
// written to the relay log.
//
// The goal_unlocked event also names the goal's top contributor
// (GoalUnlockedPayload), read in the same transaction so the unlocking
// contribution counts toward it.
//
// No active goal, a kind without Bits, Bits <= 0 or a replayed contribution
// all do nothing. Any error rolls the contribution and its events back
// together (IngestWith's savepoint); the Bits event itself is unaffected.
// The one exception is the top-contributor lookup: it is display-only, so a
// failure must never cost a counted contribution or the unlock event. It is
// passed to warn (when non-nil) for the caller to log, and goal_unlocked is
// sent without top_contributor. bitsgoals.Tx.TopContributor runs in its own
// savepoint, so the transaction is still usable after it fails.
func GoalEffect(channelTwitchID string, emit bool, warn func(error)) Effect {
	return func(tx EffectTx, event Event) error {
		ev, ok, err := BitsEventOf(event)
		if err != nil || !ok {
			return err
		}
		gtx := newGoalTx(tx.Context(), tx.Session())
		res, err := bitsgoals.CountBits(gtx, channelTwitchID, ev)
		if err != nil {
			return err
		}
		if !res.Counted || !emit {
			return nil
		}
		return appendGoalProgress(tx, gtx, res, warn)
	}
}

// appendGoalProgress appends the relay events for one counted contribution
// res: a KindGoal event with the goal's full state and, when res.JustUnlocked,
// a KindGoalUnlocked event (with the top contributor, read through gtx) right
// after it. It is shared by GoalEffect (real Bits) and AddToGoal (the
// broadcaster's manual add), so both produce identical events. A failed
// top-contributor lookup is passed to warn and omitted; any other error is
// returned for the caller to roll back.
func appendGoalProgress(tx EffectTx, gtx bitsgoals.Tx, res bitsgoals.AddResult, warn func(error)) error {
	payload, err := json.Marshal(NewGoalPayload(res.Goal))
	if err != nil {
		return fmt.Errorf("encode goal payload: %w", err)
	}
	if _, _, err := tx.Append(GoalMessageID(res.Goal), KindGoal, payload); err != nil {
		return fmt.Errorf("append goal event: %w", err)
	}
	if !res.JustUnlocked {
		return nil
	}
	top, found, err := gtx.TopContributor(res.Goal.ID)
	if err != nil {
		// Display-only: log (via warn) and omit, never roll back.
		found = false
		if warn != nil {
			warn(fmt.Errorf("goal %d top contributor for goal_unlocked: %w", res.Goal.ID, err))
		}
	}
	unlockedPayload, err := json.Marshal(NewGoalUnlockedPayload(res.Goal, top, found))
	if err != nil {
		return fmt.Errorf("encode goal_unlocked payload: %w", err)
	}
	if _, _, err := tx.Append(GoalUnlockedMessageID(res.Goal), KindGoalUnlocked, unlockedPayload); err != nil {
		return fmt.Errorf("append goal_unlocked event: %w", err)
	}
	return nil
}

// GoalStateFrame is the after-ready frame with g's current state: an ordinary
// KindGoal event frame, but with seq 0 and never stored in the log. seq 0 does
// not move an overlay's cursor (it only advances on a higher seq), and the
// connect handler writes it directly, not through the live outbox.
func GoalStateFrame(g bitsgoals.Goal, now time.Time) (ServerFrame, error) {
	payload, err := json.Marshal(NewGoalPayload(g))
	if err != nil {
		return ServerFrame{}, fmt.Errorf("encode goal payload: %w", err)
	}
	return ServerFrame{
		Type: MsgEvent,
		Event: &Event{
			Seq:             0,
			TwitchMessageId: GoalStateMessageIDPrefix + strconv.FormatInt(g.ID, 10) + ":" + strconv.FormatInt(g.Current, 10),
			Kind:            KindGoal,
			Payload:         payload,
			CreatedAt:       now.UTC(),
		},
	}, nil
}

// CurrentGoal resolves the user's Twitch id and asks the goal store for the
// goal to draw (bitsgoals.Store.GetDisplay).
func (s *service) CurrentGoal(userID int, now time.Time) (bitsgoals.Goal, bool, error) {
	u, err := s.users.GetUserById(userID)
	if err != nil {
		if errors.Is(err, db.ErrNoMoreRows) {
			return bitsgoals.Goal{}, false, nil
		}
		return bitsgoals.Goal{}, false, fmt.Errorf("current goal for user %d: %w", userID, err)
	}
	if u == nil || u.TwitchID == nil || *u.TwitchID == "" {
		return bitsgoals.Goal{}, false, nil
	}
	store := bitsgoals.NewStore(s.session())
	return store.GetDisplay(context.Background(), *u.TwitchID, now.Add(-GoalStateUnlockedWindow))
}
