package twitchbot

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
)

// rememberRecentChat keeps one chat message for the dashboard greeting. Only
// live channels are recorded; setLive(false) drops the rest. Callers have
// already filtered out the bot and the no-reply list.
func (b *Bot) rememberRecentChat(channel, text string) {
	if b.recentChat == nil {
		return
	}
	b.liveMu.Lock()
	live := b.live[strings.ToLower(channel)]
	b.liveMu.Unlock()
	if live {
		b.recentChat.Record(channel, text)
	}
}

// newRecentChatEndpoint lets core-api read a channel's buffered messages when it
// refreshes that channel's greeting. The list is empty when the channel is
// offline or quiet.
func newRecentChatEndpoint(bot *Bot) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req struct {
			BroadcasterUserLogin string `json:"twitch_login"`
		}
		if err := c.Bind(&req); err != nil || req.BroadcasterUserLogin == "" {
			return c.NoContent(http.StatusBadRequest)
		}
		return c.JSON(http.StatusOK, api.RecentChatResponse{Messages: bot.recentChat.Recent(req.BroadcasterUserLogin)})
	}
}
