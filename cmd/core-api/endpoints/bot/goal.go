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

// goalStore is the part of bitsgoals.Store the !goal endpoints use.
type goalStore interface {
	CreateGoal(ctx context.Context, channelTwitchID, title string, target int64, effectKey string) (bitsgoals.Goal, error)
	GetActive(ctx context.Context, channelTwitchID string) (bitsgoals.Goal, bool, error)
	Cancel(ctx context.Context, channelTwitchID string) (bitsgoals.Goal, error)
	TopContributors(ctx context.Context, goalID int64, limit int) ([]bitsgoals.Contributor, error)
	GetDisplay(ctx context.Context, channelTwitchID string, unlockedSince time.Time) (bitsgoals.Goal, bool, error)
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
func NewPostGoalCreateEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return postGoalCreateHandler(newGoalStore(nivekSvc), nivekSvc.Logger())
}

func postGoalCreateHandler(store goalStore, logger logrus.FieldLogger) echo.HandlerFunc {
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

		goal, err := store.CreateGoal(ctx, req.ChannelTwitchID, req.Title, req.Target, req.EffectKey)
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
// touched (bitsgoals.Store.Cancel only matches the active row).
func NewPostGoalCancelEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return postGoalCancelHandler(newGoalStore(nivekSvc), nivekSvc.Logger())
}

func postGoalCancelHandler(store goalStore, logger logrus.FieldLogger) echo.HandlerFunc {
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

		goal, err := store.Cancel(ctx, req.ChannelTwitchID)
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
