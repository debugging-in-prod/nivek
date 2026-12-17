package overlayrelay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// GoalManagerReader is the part of bitsgoals.Store GoalManager reads with.
// Create and cancel write through GoalManagerRelay.ChangeGoal instead, on a
// store bound to the relay's transaction.
type GoalManagerReader interface {
	GetActive(ctx context.Context, channelTwitchID string) (bitsgoals.Goal, bool, error)
	TopContributors(ctx context.Context, goalID int64, limit int) ([]bitsgoals.Contributor, error)
	GetDisplay(ctx context.Context, channelTwitchID string, unlockedSince time.Time) (bitsgoals.Goal, bool, error)
}

// GoalManagerRelay is the part of Service GoalManager uses.
type GoalManagerRelay interface {
	HasActiveDevice(broadcasterTwitchID string) (bool, error)
	ChangeGoal(ctx context.Context, channelTwitchID string, emit bool, change GoalChange) (GoalChangeResult, error)
	AddToGoal(ctx context.Context, req bitsgoals.AddRequest, emit bool, warn func(error)) (GoalAddResult, error)
}

// FramePusher is the part of Registry GoalManager pushes with.
type FramePusher interface {
	Push(userID int, frame ServerFrame)
}

// GoalManager is the one place a channel's Bits goal is shown, created and
// cancelled, for every caller: the !goal chat command (core-api /bot/goal)
// and the dashboard (core-api /goal). Both go through the same validation,
// the same store calls and the same overlay "goal" frame, so they cannot
// drift. Add (the broadcaster's "!goal add" test add) is bot-only. It never
// posts to chat.
type GoalManager struct {
	goals       GoalManagerReader
	relay       GoalManagerRelay
	registry    FramePusher
	ingestLocks *KeyedMutex
	logger      logrus.FieldLogger
}

// NewGoalManager builds a GoalManager. relay, registry and ingestLocks must be
// the same instances the overlay endpoints use (routes/register.go), so
// frames from every producer go out in seq order.
func NewGoalManager(goals GoalManagerReader, relay GoalManagerRelay, registry FramePusher, ingestLocks *KeyedMutex, logger logrus.FieldLogger) *GoalManager {
	return &GoalManager{goals: goals, relay: relay, registry: registry, ingestLocks: ingestLocks, logger: logger}
}

// NewGoalManagerFor builds the production GoalManager: a bitsgoals store on
// the default Postgres connection and nivekSvc's logger. core-api's /bot/goal
// (!goal) and /goal (dashboard) endpoints both build theirs here.
func NewGoalManagerFor(nivekSvc nivek.NivekService, relay Service, registry *Registry, ingestLocks *KeyedMutex) *GoalManager {
	return NewGoalManager(bitsgoals.NewStore(nivekSvc.Postgres().GetDefaultConnection()), relay, registry, ingestLocks, nivekSvc.Logger())
}

// Status returns the channel's goal: the active goal and its top
// bitsgoals.ChatTopContributors contributors, else a goal that unlocked at or
// after now - GoalStateUnlockedWindow (the window the overlay uses after
// ready), else none. Read-only. A bad channel id is ErrInvalid-wrapped.
func (m *GoalManager) Status(ctx context.Context, channelTwitchID string, now time.Time) (bitsgoals.StatusResponse, error) {
	out := bitsgoals.StatusResponse{Top: []bitsgoals.Contributor{}}
	if err := bitsgoals.ValidateChannelID(channelTwitchID); err != nil {
		return out, err
	}
	goal, found, err := m.goals.GetDisplay(ctx, channelTwitchID, now.Add(-GoalStateUnlockedWindow))
	if err != nil {
		return out, err
	}
	if !found {
		return out, nil
	}
	out.Goal = &goal
	if goal.Status == bitsgoals.StatusActive {
		top, err := m.goals.TopContributors(ctx, goal.ID, bitsgoals.ChatTopContributors)
		if err != nil {
			return bitsgoals.StatusResponse{Top: []bitsgoals.Contributor{}}, fmt.Errorf("top contributors for goal %d: %w", goal.ID, err)
		}
		if top != nil {
			out.Top = top
		}
	}
	return out, nil
}

// Create normalises req (bitsgoals.NormalizeCreateRequest) and starts an
// active goal. A channel that already has one gets status "exists" and that
// goal (best-effort, nil if it ended in the meantime), not an error. Bad input
// is an ErrInvalid-wrapped error whose text is safe to show the user; any
// other error is internal.
//
// A created goal is relayed to the broadcaster's overlay as a "goal" frame
// with status "active" (see changeAndPush).
func (m *GoalManager) Create(ctx context.Context, req bitsgoals.CreateRequest) (bitsgoals.CreateResponse, error) {
	req, err := bitsgoals.NormalizeCreateRequest(req)
	if err != nil {
		return bitsgoals.CreateResponse{}, err
	}
	goal, err := m.changeAndPush(ctx, req.ChannelTwitchID,
		func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
			return goals.CreateGoal(ctx, req.ChannelTwitchID, req.Title, req.Target, req.EffectKey)
		})
	switch {
	case err == nil:
		return bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusCreated, Goal: &goal}, nil
	case errors.Is(err, bitsgoals.ErrActiveGoalExists):
		out := bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusExists}
		active, found, gerr := m.goals.GetActive(ctx, req.ChannelTwitchID)
		if gerr != nil {
			m.logger.Warnf("[BitsGoal] read active goal after conflict %s: %v", req.ChannelTwitchID, gerr)
		} else if found {
			out.Goal = &active
		}
		return out, nil
	case errors.Is(err, bitsgoals.ErrInvalid):
		// NormalizeCreateRequest is stricter than the store, so this should not
		// happen; keep the store's wrapped text (it names the channel) out of
		// the response.
		return bitsgoals.CreateResponse{}, bitsgoals.ErrInvalid
	default:
		return bitsgoals.CreateResponse{}, err
	}
}

// Cancel cancels the channel's active goal. No active goal is status "none",
// not an error. Unlocked goals are never touched (bitsgoals.Store.Cancel only
// matches the active row). A cancelled goal is relayed to the overlay as a
// "goal" frame with status "cancelled", like Create. A bad channel id is
// ErrInvalid-wrapped.
func (m *GoalManager) Cancel(ctx context.Context, channelTwitchID string) (bitsgoals.CancelResponse, error) {
	if err := bitsgoals.ValidateChannelID(channelTwitchID); err != nil {
		return bitsgoals.CancelResponse{}, err
	}
	goal, err := m.changeAndPush(ctx, channelTwitchID,
		func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
			return goals.Cancel(ctx, channelTwitchID)
		})
	switch {
	case err == nil:
		return bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusDone, Goal: &goal}, nil
	case errors.Is(err, bitsgoals.ErrNoActiveGoal):
		return bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusNone}, nil
	default:
		return bitsgoals.CancelResponse{}, err
	}
}

// Add counts the broadcaster's manual test add ("!goal add <bits>") toward
// the channel's active goal, through relay.AddToGoal: the same contribution
// path, locking and unlock-once rule as real Bits, and the same "goal" /
// "goal_unlocked" overlay events, pushed after commit under the
// broadcaster's ingest lock. The add never shows up as a top contributor.
//
// No active goal is status "none" and a redelivered message is "duplicate"
// (nothing changes); neither is an error. Bad input is ErrInvalid-wrapped.
// Who may add is the caller's check (the bot allows the broadcaster only).
func (m *GoalManager) Add(ctx context.Context, req bitsgoals.AddRequest) (bitsgoals.AddResponse, error) {
	if err := bitsgoals.ValidateAddRequest(req); err != nil {
		return bitsgoals.AddResponse{}, err
	}
	// Outside the lock: a DB read that does not need to serialise.
	emit, err := m.relay.HasActiveDevice(req.ChannelTwitchID)
	if err != nil {
		m.logger.Warnf("[BitsGoal] active-device check for %s failed, emitting goal event anyway: %v", req.ChannelTwitchID, err)
		emit = true
	}
	warn := func(err error) {
		m.logger.Warnf("[BitsGoal] manual add for %s: %v", req.ChannelTwitchID, err)
	}

	unlock := m.ingestLocks.Lock(req.ChannelTwitchID)
	defer unlock()

	res, err := m.relay.AddToGoal(ctx, req, emit, warn)
	switch {
	case errors.Is(err, bitsgoals.ErrNoActiveGoal):
		return bitsgoals.AddResponse{Status: bitsgoals.AddStatusNone}, nil
	case err != nil:
		return bitsgoals.AddResponse{}, err
	}
	if res.EmitErr != nil {
		m.logger.Errorf("[BitsGoal] manual add to goal %d for channel %s, overlay goal event skipped: %v",
			res.Result.Goal.ID, req.ChannelTwitchID, res.EmitErr)
	}
	for _, event := range res.Events {
		m.registry.Push(event.UserId, ServerFrame{Type: MsgEvent, Event: &event})
	}
	goal := res.Result.Goal
	if !res.Result.Counted {
		return bitsgoals.AddResponse{Status: bitsgoals.AddStatusDuplicate, Goal: &goal}, nil
	}
	return bitsgoals.AddResponse{Status: bitsgoals.AddStatusAdded, Goal: &goal, Unlocked: res.Result.JustUnlocked}, nil
}

// changeAndPush runs a goal create or cancel through relay.ChangeGoal and
// returns exactly what the change returned.
//
// When the change succeeds and the broadcaster has an active overlay device,
// a "goal" event with the goal's full state (status "active" after create,
// "cancelled" after cancel) is appended to the relay log in the same
// transaction and pushed to a live overlay after commit. The broadcaster's
// ingest lock is held across both, like every other producer, so live frames
// stay in seq order. A failed change (already active, no active goal,
// invalid, a DB error) appends and pushes nothing.
//
// The overlay side never changes the result: a failed device lookup fails
// open (like B2's goal frames and !slots), and a failed append is rolled back
// on its own and logged (ids and error only). Registry.Push cannot fail or
// block: a wedged overlay is dropped and replays the stored frame on
// reconnect.
func (m *GoalManager) changeAndPush(ctx context.Context, channelTwitchID string, change GoalChange) (bitsgoals.Goal, error) {
	// Outside the lock: a DB read that does not need to serialise.
	emit, err := m.relay.HasActiveDevice(channelTwitchID)
	if err != nil {
		m.logger.Warnf("[BitsGoal] active-device check for %s failed, emitting goal event anyway: %v", channelTwitchID, err)
		emit = true
	}

	unlock := m.ingestLocks.Lock(channelTwitchID)
	defer unlock()

	res, err := m.relay.ChangeGoal(ctx, channelTwitchID, emit, change)
	if err != nil {
		return bitsgoals.Goal{}, err
	}
	if res.EmitErr != nil {
		m.logger.Errorf("[BitsGoal] goal %d for channel %s is now %s, overlay goal event skipped: %v",
			res.Goal.ID, channelTwitchID, res.Goal.Status, res.EmitErr)
	}
	if res.Appended {
		event := res.Event
		m.registry.Push(event.UserId, ServerFrame{
			Type:  MsgEvent,
			Event: &event,
		})
	}
	return res.Goal, nil
}
