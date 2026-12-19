package currency

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// NewGetSettingsEndpoint returns the session channel's settings as a
// slots.ChannelSettingsResponse: the stored row as the bot applies it, or the
// defaults with "configured": false when the channel has no row yet.
func NewGetSettingsEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	return getSettingsHandler(slots.NewCurrencySettingsService(svc), svc.Logger())
}

func getSettingsHandler(settings slots.NivekCurrencySettingsService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID, ok, resp := sessionChannelID(c)
		if !ok {
			return resp
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), settingsRequestTimeout)
		defer cancel()

		out, err := settings.Get(ctx, channelID)
		if err != nil {
			logger.Errorf("[Currency] dashboard settings get %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
		return c.JSON(http.StatusOK, out)
	}
}
