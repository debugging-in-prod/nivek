package bot

import (
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// NewPostOverlayActivityEndpoint pushes a channel's chat activity level, scored
// by the bot, to the broadcaster's connected overlay as an ephemeral
// "chat_activity" frame.
//
// Like NewPostOverlayCommandEndpoint it takes only the overlay registry, so a
// level cannot be stored or replayed. registry must be the instance the connect
// endpoint registers overlays in (routes/register.go).
func NewPostOverlayActivityEndpoint(registry *overlayrelay.Registry) echo.HandlerFunc {
	return postOverlayActivityHandler(registry, time.Now)
}

func postOverlayActivityHandler(registry ephemeralPusher, now func() time.Time) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req overlayrelay.ActivityRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := overlayrelay.ValidateActivityRequest(req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		delivered := registry.PushEphemeral(req.ChannelTwitchID, overlayrelay.ActivityFrame(req, now()))
		return c.JSON(http.StatusOK, overlayrelay.ActivityResponse{Delivered: delivered})
	}
}
