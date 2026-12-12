package goal

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// createGoalRequest is the dashboard's create body. There is deliberately no
// channel field: the channel is the session user's.
type createGoalRequest struct {
	Target    int64  `json:"target"`
	EffectKey string `json:"effect_key"`
	Title     string `json:"title"`
}

// NewCreateGoalEndpoint starts a goal on the session channel with the same
// rules as !goal <bits> <effect> <title> (bitsgoals.NormalizeCreateRequest)
// and relays it to the overlay as the same "goal" frame. 200 with a
// bitsgoals.CreateResponse (status "created") on success, 409 when a goal is
// already active, 400 for bad input.
func NewCreateGoalEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return createGoalHandler(overlayrelay.NewGoalManagerFor(svc, relay, registry, ingestLocks), svc.Logger())
}

func createGoalHandler(goals *overlayrelay.GoalManager, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}
		var req createGoalRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), goalRequestTimeout)
		defer cancel()

		out, err := goals.Create(ctx, bitsgoals.CreateRequest{
			ChannelTwitchID: channelID,
			Target:          req.Target,
			EffectKey:       req.EffectKey,
			Title:           req.Title,
		})
		switch {
		case err == nil && out.Status == bitsgoals.CreateStatusExists:
			return c.JSON(http.StatusConflict, map[string]string{"error": "a goal is already active; cancel it first"})
		case err == nil:
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, bitsgoals.ErrInvalid):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[BitsGoal] dashboard create %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
	}
}
