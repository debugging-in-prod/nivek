package activity

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	activitySvc "github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// updateActivityRequest is a pointer so a missing "enabled" is a 400 instead
// of silently turning the activity off.
type updateActivityRequest struct {
	Enabled *bool `json:"enabled"`
}

type updateActivityResponse struct {
	Key     activitySvc.Key `json:"key"`
	Enabled bool            `json:"enabled"`
}

// NewUpdateActivityEndpoint turns one activity (:key) on or off for the
// session channel. It only writes the switch: the activity's saved data is
// untouched. 400 without "enabled", 404 for an unknown or unavailable
// activity.
func NewUpdateActivityEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	return updateActivityHandler(activitySvc.NewService(svc), svc.Logger())
}

func updateActivityHandler(activities activitySvc.NivekActivityService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}
		var req updateActivityRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		if req.Enabled == nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "enabled is required"})
		}
		key := activitySvc.Key(c.Param("key"))

		ctx, cancel := context.WithTimeout(c.Request().Context(), activityRequestTimeout)
		defer cancel()

		err := activities.Set(ctx, channelID, key, *req.Enabled)
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, updateActivityResponse{Key: key, Enabled: *req.Enabled})
		case errors.Is(err, activitySvc.ErrUnknown):
			return c.JSON(http.StatusNotFound, map[string]string{"error": "unknown activity"})
		case errors.Is(err, activitySvc.ErrUnavailable):
			return c.JSON(http.StatusNotFound, map[string]string{"error": "this activity isn't available yet"})
		default:
			logger.Errorf("[Activity] set %s for %s: %v", key, channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
	}
}
