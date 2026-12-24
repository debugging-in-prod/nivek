// Package activity serves the dashboard's per-activity On/Off switches. Every
// route runs behind the session JWT middleware, and the channel is always the
// session user's linked Twitch id, never a value from the request.
package activity

import (
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// activityRequestTimeout bounds each switch read or save.
const activityRequestTimeout = 5 * time.Second

// sessionChannelID returns the session user's Twitch id. It writes the error
// response itself and returns ok=false when there is no session user (401) or
// no linked Twitch account (403).
func sessionChannelID(c echo.Context) (string, bool, error) {
	u, ok := c.Get("user").(*userlib.User)
	if !ok || u == nil {
		return "", false, c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}
	if u.TwitchID == nil || strings.TrimSpace(*u.TwitchID) == "" {
		return "", false, c.JSON(http.StatusForbidden, map[string]string{"error": "no linked twitch account"})
	}
	return strings.TrimSpace(*u.TwitchID), true, nil
}
