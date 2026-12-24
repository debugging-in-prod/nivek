package bot

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// activityRequestTimeout bounds one switch lookup on the server side; the bot
// gives up sooner.
const activityRequestTimeout = 5 * time.Second

// NewGetActivitiesEndpoint returns one channel's activity switches (Twitch id
// in :bid) so the bot can skip the ones the streamer turned off. Read-only.
func NewGetActivitiesEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return getActivitiesHandler(activity.NewService(nivekSvc), nivekSvc.Logger())
}

func getActivitiesHandler(activities activity.NivekActivityService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		bid := c.Param("bid")
		if bid == "" {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "missing broadcaster twitch id"})
		}
		ctx, cancel := context.WithTimeout(c.Request().Context(), activityRequestTimeout)
		defer cancel()

		states, err := activities.List(ctx, bid)
		if err != nil {
			logger.Errorf("[Activity] bot lookup %s: %v", bid, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "activity lookup failed"})
		}
		return c.JSON(http.StatusOK, activity.StatesResponse{Activities: states})
	}
}
