package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/greeting"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchauth"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchbot"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

// The bot has no Postgres dependency. It reaches all persistent state through
// core-api over HMAC-authed HTTPS (see internal/libraries/twitchbot/
// coreapiclient.go). Required Pi-side env:
//
//	CORE_API_URL       — e.g. https://peanutbudderbot.com
//	BOT_API_HMAC_KEY   — hex, must match the key core-api validates against
//	TWITCH_BOT_USERNAME, TWITCH_BOT_OAUTH
//	EXECUTOR_WS_URL, OVERSEER_HMAC_KEY (for DF Twitch-plays)
//	TWITCH_BOT_ID      — optional, defaults to twitchbot.DefaultBotID
func main() {
	coreAPIURL := getEnv("CORE_API_URL", "")
	botHmacKey := getEnv("BOT_API_HMAC_KEY", "")
	if coreAPIURL == "" || botHmacKey == "" {
		log.Fatal("Missing required environment variables: CORE_API_URL, BOT_API_HMAC_KEY")
	}

	coreAPI, err := api.NewCoreAPIClient(coreAPIURL, botHmacKey)
	if err != nil {
		log.Fatalf("Failed to create core-api client: %v", err)
	}

	clientID := getEnv("TWITCH_CLIENT_ID", "")
	clientSecret := getEnv("TWITCH_CLIENT_SECRET", "")
	refreshToken := getEnv("TWITCH_BOT_REFRESH", "")
	eventSubSecret := getEnv("TWITCH_EVENTSUB_SECRET", "")

	// Fail soft if core-api is down at boot: retry with bounded backoff, then
	// start with only the permanent home channels and let the bot keep
	// retrying in the background (twitchbot/channel_loader.go, #191).
	channels, channelsLoaded := twitchbot.LoadChannelsAtBoot(coreAPI)

	config := twitchbot.Config{
		BotUsername:     getEnv("TWITCH_BOT_USERNAME", ""),
		BotId:           getEnv("TWITCH_BOT_ID", twitchbot.DefaultBotID),
		BotOAuth:        getEnv("TWITCH_BOT_OAUTH", ""),
		ClientID:        clientID,
		Channels:        channels,
		ChannelsPending: !channelsLoaded,
		StoragePath:     getEnv("TWITCH_STORAGE_PATH", "./data/twitch-counters.json"),
		Timezone:        getEnv("TWITCH_TIMEZONE", "America/New_York"),
		ExecutorWSURL:   getEnv("EXECUTOR_WS_URL", ""),
		OverseerHmacKey: getEnv("OVERSEER_HMAC_KEY", ""),
		NoReplyLogins:   twitchbot.ParseNoReplyLogins(os.Getenv("TWITCH_BOT_NO_REPLY_LOGINS")),

		// All optional; empty keeps each feature off / on its default exactly
		// as when the libraries read these themselves (R5.1).
		DeepLAPIKey:          getEnv("DEEPL_API_KEY", ""),
		DiscordWebhookURL:    getEnv("TWITCH_BOT_DISCORD_WEBHOOK", ""),
		WebhookListenAddress: getEnv("WEBHOOK_LISTEN_ADDRESS", ""),
		EventSubSecret:       eventSubSecret,
		GreetingChatEnabled:  greeting.ParseEnabled(os.Getenv("GREETING_LLM_ENABLED")),
	}
	log.Printf("Ignoring chat from %d no-reply logins (built-in bot accounts + TWITCH_BOT_NO_REPLY_LOGINS %v + the bot's own login)",
		twitchbot.NoReplyLoginCount(config.NoReplyLogins, config.BotUsername), config.NoReplyLogins)

	// Auto-refresh the IRC token when client creds + a refresh token are present
	// (all three must belong to the same Twitch app). Falls back to the static
	// TWITCH_BOT_OAUTH otherwise.
	if clientID != "" && clientSecret != "" && refreshToken != "" {
		config.TokenProvider = twitchauth.NewRefresher(clientID, clientSecret, refreshToken).Token
		log.Println("Twitch IRC token auto-refresh enabled")
	} else {
		log.Println("Twitch IRC token auto-refresh disabled (set TWITCH_CLIENT_ID, TWITCH_CLIENT_SECRET, TWITCH_BOT_REFRESH to enable); using static TWITCH_BOT_OAUTH")
	}

	// App access token for Helix Send Chat Message so the bot's messages earn the
	// Chat Bot Badge. Only client creds are needed (client-credentials grant);
	// sends the app token can't authorize fall back to the user token.
	if clientID != "" && clientSecret != "" {
		config.AppTokenProvider = twitchauth.NewAppTokenSource(clientID, clientSecret).Token
		log.Println("Chat Bot Badge send path enabled (app access token)")
	} else {
		log.Println("Chat Bot Badge send path disabled (set TWITCH_CLIENT_ID + TWITCH_CLIENT_SECRET to enable); sending with user token")
	}

	if config.BotUsername == "" {
		log.Fatal("Missing required environment variable: TWITCH_BOT_USERNAME")
	}
	if config.BotOAuth == "" && config.TokenProvider == nil {
		log.Fatal("Need TWITCH_BOT_OAUTH, or TWITCH_CLIENT_ID + TWITCH_CLIENT_SECRET + TWITCH_BOT_REFRESH for auto-refresh")
	}

	twitchClient, err := twitcheventsub.NewClient(twitcheventsub.Config{
		ClientID:       clientID,
		ClientSecret:   clientSecret,
		EventSubSecret: eventSubSecret,
		BotUserID:      config.BotId,
	})

	bot, err := twitchbot.NewBot(coreAPI, twitchClient, config)
	if err != nil {
		log.Fatalf("Failed to create bot: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	errChan := make(chan error, 1)
	go func() {
		errChan <- bot.Start(ctx)
	}()

	select {
	case <-sigChan:
		log.Println("Received shutdown signal, gracefully stopping bot...")
		cancel()
		bot.Stop()
	case err := <-errChan:
		if err != nil {
			log.Fatalf("Bot error: %v", err)
		}
	}

	log.Println("Bot stopped successfully")
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}
