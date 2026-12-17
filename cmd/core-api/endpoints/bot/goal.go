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

// NewGetGoalStatusEndpoint returns the channel's goal for a bare !goal
// (?channel_twitch_id=...): the active goal and its top contributors, else a
// goal that unlocked within overlayrelay.GoalStateUnlockedWindow (the same
// window the overlay uses after ready), else none. Read-only.
func NewGetGoalStatusEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return getGoalStatusHandler(overlayrelay.NewGoalManagerFor(nivekSvc, relay, registry, ingestLocks), time.Now, nivekSvc.Logger())
}

func getGoalStatusHandler(goals *overlayrelay.GoalManager, now func() time.Time, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID := c.QueryParam("channel_twitch_id")
		if err := bitsgoals.ValidateChannelID(channelID); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Status(ctx, channelID, now())
		if err != nil {
			logger.Errorf("[BitsGoal] status %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal lookup failed"})
		}
		return c.JSON(http.StatusOK, out)
	}
}

// NewPostGoalCreateEndpoint starts an active goal for !goal <bits> <effect>
// <title>. A channel that already has one gets 200 with status "exists" and
// that goal (so the bot can show its progress), not an error. A created goal
// is relayed to the broadcaster's overlay as a "goal" frame with status
// "active" (overlayrelay.GoalManager.Create).
func NewPostGoalCreateEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postGoalCreateHandler(overlayrelay.NewGoalManagerFor(nivekSvc, relay, registry, ingestLocks), nivekSvc.Logger())
}

func postGoalCreateHandler(goals *overlayrelay.GoalManager, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req bitsgoals.CreateRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}

		// Tied to the request: if the bot hangs up, the insert either commits
		// (a retry then reports "exists") or rolls back. Both are consistent.
		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Create(ctx, req)
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, bitsgoals.ErrInvalid):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[BitsGoal] create %s: %v", req.ChannelTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal create failed"})
		}
	}
}

// NewPostGoalAddEndpoint counts the broadcaster's manual test add for !goal
// add <bits> (overlayrelay.GoalManager.Add): the same contribution path and
// overlay "goal" / "goal_unlocked" events as real Bits, never listed as a top
// contributor. No active goal is 200 with status "none"; a redelivered chat
// message is 200 with status "duplicate". Only the bot calls this, and it
// allows the broadcaster only.
func NewPostGoalAddEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postGoalAddHandler(overlayrelay.NewGoalManagerFor(nivekSvc, relay, registry, ingestLocks), nivekSvc.Logger())
}

func postGoalAddHandler(goals *overlayrelay.GoalManager, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req bitsgoals.AddRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}

		// Tied to the request: if the bot hangs up, the add either commits (a
		// retry with the same message id is then "duplicate") or rolls back.
		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Add(ctx, req)
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, bitsgoals.ErrInvalid):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[BitsGoal] manual add %s: %v", req.ChannelTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal add failed"})
		}
	}
}

// NewPostGoalCancelEndpoint cancels the channel's active goal for !goal
// cancel. No active goal is 200 with status "none". A cancelled goal is
// relayed to the overlay as a "goal" frame with status "cancelled"
// (overlayrelay.GoalManager.Cancel).
func NewPostGoalCancelEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postGoalCancelHandler(overlayrelay.NewGoalManagerFor(nivekSvc, relay, registry, ingestLocks), nivekSvc.Logger())
}

func postGoalCancelHandler(goals *overlayrelay.GoalManager, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req bitsgoals.CancelRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Cancel(ctx, req.ChannelTwitchID)
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, bitsgoals.ErrInvalid):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[BitsGoal] cancel %s: %v", req.ChannelTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "goal cancel failed"})
		}
	}
}
