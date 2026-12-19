// Package currency serves the dashboard's Currency & Slots settings panel:
// read and save the signed-in broadcaster's nivek.channel_currency_settings
// row (unit name, start balance, default bet, odds, payout, slots on/off, and
// the channel points reward and rate).
//
// Every route runs behind the session JWT middleware, and the channel is
// always the session user's linked Twitch id, never a value from the request,
// so a user can only see or change their own channel's settings. The dashboard
// has no moderator concept, so only the broadcaster can manage them.
//
// The work is done by slots.NivekCurrencySettingsService. Nothing here posts
// to chat; !slots, !roulette and channel points redemptions pick up a saved
// value on their next call.
package currency

import (
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// settingsRequestTimeout bounds each settings call, like the goal endpoints.
const settingsRequestTimeout = 5 * time.Second

// sessionChannelID returns the session user's Twitch id. It writes the error
// response itself and returns ok=false when there is no session user (401) or
// no linked Twitch account (403: signed in, but not a broadcaster nivek knows).
// Same rule as the dashboard goal endpoints.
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
