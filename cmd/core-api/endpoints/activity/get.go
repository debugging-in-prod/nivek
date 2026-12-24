package activity

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	activitySvc "github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// NewGetActivitiesEndpoint returns the session channel's switch for every
// activity (activity.StatesResponse); unsaved ones are on.
func NewGetActivitiesEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	return getActivitiesHandler(activitySvc.NewService(svc), svc.Logger())
}

func getActivitiesHandler(activities activitySvc.NivekActivityService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}
		ctx, cancel := context.WithTimeout(c.Request().Context(), activityRequestTimeout)
		defer cancel()

		states, err := activities.List(ctx, channelID)
		if err != nil {
			logger.Errorf("[Activity] list %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
		return c.JSON(http.StatusOK, activitySvc.StatesResponse{Activities: states})
	}
}
