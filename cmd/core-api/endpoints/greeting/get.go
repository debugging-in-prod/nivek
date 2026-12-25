// Package greeting serves the personalised line beside the dashboard header
// greeting (docs/LOCAL_GREETING_LLM.md).
package greeting

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/botclient"
	greetingSvc "github.com/tim-the-toolman-taylor/nivek/internal/libraries/greeting"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// greetingGetter is the slice of *greetingSvc.Service the handler uses.
type greetingGetter interface {
	Get(ch greetingSvc.Channel) greetingSvc.Result
}

// NewGetGreetingEndpoint returns the session channel's cached greeting. It
// answers at once with whatever is cached; {} when the feature is off.
func NewGetGreetingEndpoint(svc nivek.NivekService) echo.HandlerFunc {
	cfg, _ := svc.CustomConfig().(coreconfig.CoreAPIConfig)
	return getGreetingHandler(newService(cfg, svc.Logger()))
}

func getGreetingHandler(greetings greetingGetter) echo.HandlerFunc {
	return func(c echo.Context) error {
		u, ok := c.Get("user").(*userlib.User)
		if !ok || u == nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}
		c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
		ch := greetingSvc.Channel{TwitchID: deref(u.TwitchID), Login: deref(u.TwitchLogin), Name: deref(u.TwitchDisplayName)}
		if ch.Name == "" {
			ch.Name = ch.Login
		}
		return c.JSON(http.StatusOK, greetings.Get(ch))
	}
}

// newService wires the greeting service from core-api's existing Twitch and
// bot credentials. A source that isn't configured is left out.
func newService(cfg coreconfig.CoreAPIConfig, logger *logrus.Logger) *greetingSvc.Service {
	greetingCfg := cfg.GreetingLLM()
	if !greetingCfg.Enabled {
		return nil
	}
	var channels greetingSvc.ChannelReader
	if client, err := twitcheventsub.NewClient(twitcheventsub.Config{
		ClientID:       cfg.TwitchClientID,
		ClientSecret:   cfg.TwitchClientSecret,
		EventSubSecret: cfg.TwitchEventSubSecret,
		CallbackURL:    cfg.TwitchEventSubCallbackURL,
	}); err != nil {
		logger.Warnf("[Greeting] Twitch channel info disabled: %v", err)
	} else {
		channels = client
	}
	var chat greetingSvc.ChatReader
	if client, err := botclient.NewClient(cfg.BotInternalURL, cfg.BotAPIHMACKey); err != nil {
		logger.Warnf("[Greeting] recent chat disabled: %v", err)
	} else {
		chat = client
	}
	logger.Infof("[Greeting] enabled: model %s, timeout %s, ttl %s", greetingCfg.Model, greetingCfg.Timeout, greetingCfg.TTL)
	llm := greetingSvc.NewLLMClient(greetingCfg.URL, greetingCfg.Model, greetingCfg.APIKey, greetingCfg.Timeout)
	return greetingSvc.NewService(greetingCfg, llm, channels, chat, logger.Warnf)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
