package goal

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// NewCancelGoalEndpoint cancels the session channel's active goal, like
// !goal cancel, and relays the same "goal" frame (status "cancelled"). 200
// with a bitsgoals.CancelResponse on success, 404 when there is no active
// goal. Unlocked goals are never touched.
func NewCancelGoalEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return cancelGoalHandler(overlayrelay.NewGoalManagerFor(svc, relay, registry, ingestLocks), svc.Logger())
}

func cancelGoalHandler(goals *overlayrelay.GoalManager, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Cancel(ctx, channelID)
		switch {
		case err != nil:
			logger.Errorf("[BitsGoal] dashboard cancel %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		case out.Status == bitsgoals.CancelStatusNone:
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no active goal"})
		default:
			return c.JSON(http.StatusOK, out)
		}
	}
}
