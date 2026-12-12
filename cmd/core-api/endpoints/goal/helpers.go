// Package goal serves the dashboard's Bits goal panel (B6): show, create and
// cancel the signed-in broadcaster's group Bits goal.
//
// Every route runs behind the session JWT middleware, and the channel is
// always the session user's linked Twitch id, never a value from the request,
// so a user can only see or change their own channel's goal. The dashboard
// has no moderator concept, so only the broadcaster can manage it here (mods
// use !goal in chat).
//
// The work is done by overlayrelay.GoalManager, the same code the !goal chat
// command's /bot/goal endpoints call: one validation rule, one store, and the
// same "goal" overlay frame on create and cancel. Nothing here posts to chat.
package goal

import (
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// goalRequestTimeout bounds each goal call, like the bot endpoints.
const goalRequestTimeout = 5 * time.Second

// sessionChannelID returns the session user's Twitch id. It writes the error
// response itself and returns ok=false when there is no session user (401) or
// no linked Twitch account (403: signed in, but not a broadcaster nivek knows).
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
