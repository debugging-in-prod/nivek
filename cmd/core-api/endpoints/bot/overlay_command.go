package bot

import (
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// ephemeralPusher is the part of *overlayrelay.Registry the live-only overlay
// endpoints (command, activity) use.
type ephemeralPusher interface {
	PushEphemeral(broadcasterTwitchID string, frame overlayrelay.ServerFrame) bool
}

// NewPostOverlayCommandEndpoint pushes one chat command the bot has already
// evaluated to the broadcaster's connected overlay, as an ephemeral "command"
// frame.
//
// It takes the overlay registry and nothing else on purpose: with no relay
// service and no database, a command cannot be written to overlay_event or take
// a seq. registry must be the instance the connect endpoint registers overlays
// in (routes/register.go).
func NewPostOverlayCommandEndpoint(registry *overlayrelay.Registry) echo.HandlerFunc {
	return postOverlayCommandHandler(registry, time.Now)
}

func postOverlayCommandHandler(registry ephemeralPusher, now func() time.Time) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req overlayrelay.CommandRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := overlayrelay.ValidateCommandRequest(req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		delivered := registry.PushEphemeral(req.ChannelTwitchID, overlayrelay.CommandFrame(req, now()))
		return c.JSON(http.StatusOK, overlayrelay.CommandResponse{Delivered: delivered})
	}
}
