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
func NewPutSettingsEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	return putSettingsHandler(slots.NewCurrencySettingsService(svc), svc.Logger())
}

func putSettingsHandler(settings slots.NivekCurrencySettingsService, logger logrus.FieldLogger) echo.HandlerFunc {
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
			return c.JSON(http.StatusOK, out)
		case errors.Is(err, slots.ErrInvalidRequest):
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			logger.Errorf("[Currency] dashboard settings save %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
	}
}
