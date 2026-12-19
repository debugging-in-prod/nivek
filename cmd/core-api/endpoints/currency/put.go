package currency

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// NewPutSettingsEndpoint replaces the session channel's settings row with a
// slots.ChannelSettingsRequest (every field required except
// channel_points_reward_id; null or blank turns channel points off). 200 with
// the saved slots.ChannelSettingsResponse, 400 with a readable message for
// bad input (nothing is written).
//
// onSaved, when non-nil, is called with the channel after every successful
// save. routes/register.go passes the overlay package's channel points
// subscription sync, which keeps the channel's redemption EventSub
// subscription in line with channel_points_reward_id. It must not block (the
// sync runs in its own goroutine) and cannot affect the response.
func NewPutSettingsEndpoint(svc nivek.NivekService, onSaved func(channelTwitchID string)) echo.HandlerFunc {
	return putSettingsHandler(slots.NewCurrencySettingsService(svc), svc.Logger(), onSaved)
}

func putSettingsHandler(settings slots.NivekCurrencySettingsService, logger logrus.FieldLogger, onSaved func(channelTwitchID string)) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}
		var req slots.ChannelSettingsRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), settingsRequestTimeout)
		defer cancel()

		out, err := settings.Save(ctx, channelID, req)
		switch {
		case err == nil:
			notifySaved(logger, onSaved, channelID)
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, slots.ErrInvalidRequest):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[Currency] dashboard settings save %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
	}
}

// notifySaved runs the save hook, recovering a panic so it can never fail a
// save that already committed.
func notifySaved(logger logrus.FieldLogger, onSaved func(string), channelID string) {
	if onSaved == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf("[Currency] settings save hook panic for %s: %v", channelID, r)
		}
	}()
	onSaved(channelID)
}
