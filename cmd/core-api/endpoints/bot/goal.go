package bot

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// goalRequestTimeout bounds each !goal store call. The bot gives up on its
// own (shorter-or-equal) timeout; this keeps the server side bounded too.
const goalRequestTimeout = 5 * time.Second

// goalStore is the part of bitsgoals.Store the !goal endpoints read with.
// Create and cancel write through goalRelay.ChangeGoal instead, on a store
// bound to the relay's transaction.
type goalStore interface {
	GetActive(ctx context.Context, channelTwitchID string) (bitsgoals.Goal, bool, error)
	TopContributors(ctx context.Context, goalID int64, limit int) ([]bitsgoals.Contributor, error)
	GetDisplay(ctx context.Context, channelTwitchID string, unlockedSince time.Time) (bitsgoals.Goal, bool, error)
}

// goalRelay is the part of overlayrelay.Service the create and cancel
// endpoints use.
type goalRelay interface {
	HasActiveDevice(broadcasterTwitchID string) (bool, error)
	ChangeGoal(ctx context.Context, channelTwitchID string, emit bool, change overlayrelay.GoalChange) (overlayrelay.GoalChangeResult, error)
}

func newGoalStore(nivekSvc nivek.NivekService) goalStore {
	return bitsgoals.NewStore(nivekSvc.Postgres().GetDefaultConnection())
}

// NewGetGoalStatusEndpoint returns the channel's goal for a bare !goal
// (?channel_twitch_id=...): the active goal and its top contributors, else a
// goal that unlocked within overlayrelay.GoalStateUnlockedWindow (the same
// window the overlay uses after ready), else none. Read-only.
func NewGetGoalStatusEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return getGoalStatusHandler(newGoalStore(nivekSvc), time.Now, nivekSvc.Logger())
}

func getGoalStatusHandler(store goalStore, now func() time.Time, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID := c.QueryParam("channel_twitch_id")
		if err := bitsgoals.ValidateChannelID(channelID); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out := bitsgoals.StatusResponse{Top: []bitsgoals.Contributor{}}
		goal, found, err := store.GetDisplay(ctx, channelID, now().Add(-overlayrelay.GoalStateUnlockedWindow))
		if err != nil {
			logger.Errorf("[BitsGoal] status %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal lookup failed"})
		}
		if !found {
			return c.JSON(http.StatusOK, out)
		}
		out.Goal = &goal
		if goal.Status == bitsgoals.StatusActive {
			top, err := store.TopContributors(ctx, goal.ID, bitsgoals.ChatTopContributors)
			if err != nil {
				logger.Errorf("[BitsGoal] top contributors %s/%d: %v", channelID, goal.ID, err)
				return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal lookup failed"})
			}
			if top != nil {
				out.Top = top
			}
		}
		return c.JSON(http.StatusOK, out)
	}
}

// NewPostGoalCreateEndpoint starts an active goal for !goal <bits> <effect>
// <title>. A channel that already has one gets 200 with status "exists" and
// that goal (so the bot can show its progress), not an error.
//
// A created goal is also relayed to the broadcaster's overlay as a "goal"
// frame with status "active" (changeGoalAndPush). relay, registry and
// ingestLocks must be the same instances the overlay endpoints use
// (routes/register.go), as for !slots.
func NewPostGoalCreateEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postGoalCreateHandler(newGoalStore(nivekSvc), relay, registry, ingestLocks, nivekSvc.Logger())
}

func postGoalCreateHandler(store goalStore, relay goalRelay, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req bitsgoals.CreateRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		req, err := bitsgoals.NormalizeCreateRequest(req)
		if err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		// Tied to the request: if the bot hangs up, the insert either commits
		// (a retry then reports "exists") or rolls back. Both are consistent.
		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		goal, err := changeGoalAndPush(ctx, relay, registry, ingestLocks, logger, req.ChannelTwitchID,
			func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
				return goals.CreateGoal(ctx, req.ChannelTwitchID, req.Title, req.Target, req.EffectKey)
			})
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusCreated, Goal: &goal})
		case errors.Is(err, bitsgoals.ErrActiveGoalExists):
			out := bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusExists}
			// Best-effort: the reply can show the active goal's progress. If it
			// ended between the two queries, or the read fails, the status is
			// still "exists" without a goal.
			active, found, gerr := store.GetActive(ctx, req.ChannelTwitchID)
			if gerr != nil {
				logger.Warnf("[BitsGoal] read active goal after conflict %s: %v", req.ChannelTwitchID, gerr)
			} else if found {
				out.Goal = &active
			}
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, bitsgoals.ErrInvalid):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid goal"})
		default:
			logger.Errorf("[BitsGoal] create %s: %v", req.ChannelTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal create failed"})
		}
	}
}

// NewPostGoalCancelEndpoint cancels the channel's active goal for !goal
// cancel. No active goal is 200 with status "none". Unlocked goals are never
// touched (bitsgoals.Store.Cancel only matches the active row). A cancelled
// goal is relayed to the overlay as a "goal" frame with status "cancelled",
// like create.
func NewPostGoalCancelEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postGoalCancelHandler(relay, registry, ingestLocks, nivekSvc.Logger())
}

func postGoalCancelHandler(relay goalRelay, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req bitsgoals.CancelRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := bitsgoals.ValidateChannelID(req.ChannelTwitchID); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		goal, err := changeGoalAndPush(ctx, relay, registry, ingestLocks, logger, req.ChannelTwitchID,
			func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error) {
				return goals.Cancel(ctx, req.ChannelTwitchID)
			})
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusDone, Goal: &goal})
		case errors.Is(err, bitsgoals.ErrNoActiveGoal):
			return c.JSON(http.StatusOK, bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusNone})
		default:
			logger.Errorf("[BitsGoal] cancel %s: %v", req.ChannelTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal cancel failed"})
		}
	}
}

// changeGoalAndPush runs a !goal create or cancel through relay.ChangeGoal
// and returns exactly what the change returned, so the handlers respond as
// they did with a plain store call.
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
func changeGoalAndPush(ctx context.Context, relay goalRelay, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger, channelTwitchID string, change overlayrelay.GoalChange) (bitsgoals.Goal, error) {
	// Outside the lock: a DB read that does not need to serialise.
	emit, err := relay.HasActiveDevice(channelTwitchID)
	if err != nil {
		logger.Warnf("[BitsGoal] active-device check for %s failed, emitting goal event anyway: %v", channelTwitchID, err)
		emit = true
	}

	unlock := ingestLocks.Lock(channelTwitchID)
	defer unlock()

	res, err := relay.ChangeGoal(ctx, channelTwitchID, emit, change)
	if err != nil {
		return bitsgoals.Goal{}, err
	}
	if res.EmitErr != nil {
		logger.Errorf("[BitsGoal] goal %d for channel %s is now %s, overlay goal event skipped: %v",
			res.Goal.ID, channelTwitchID, res.Goal.Status, res.EmitErr)
	}
	if res.Appended {
		event := res.Event
		registry.Push(event.UserId, overlayrelay.ServerFrame{
			Type:  overlayrelay.MsgEvent,
			Event: &event,
		})
	}
	return res.Goal, nil
}
