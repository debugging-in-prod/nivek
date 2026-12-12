package goal

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// NewGetGoalEndpoint returns the session channel's goal as a
// bitsgoals.StatusResponse: the active goal and its top 3 contributors, else
// a goal that unlocked within overlayrelay.GoalStateUnlockedWindow, else
// {"goal": null, "top": []}. Same answer as a bare !goal.
func NewGetGoalEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return getGoalHandler(overlayrelay.NewGoalManagerFor(svc, relay, registry, ingestLocks), time.Now, svc.Logger())
}

func getGoalHandler(goals *overlayrelay.GoalManager, now func() time.Time, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Status(ctx, channelID, now())
		if err != nil {
			logger.Errorf("[BitsGoal] dashboard status %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
		return c.JSON(http.StatusOK, out)
	}
}
