package twitchbot

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchsig"
)

// Notification message types
const (
	MESSAGE_TYPE_VERIFICATION = "webhook_callback_verification"
	MESSAGE_TYPE_NOTIFICATION = "notification"
	MESSAGE_TYPE_REVOCATION   = "revocation"
)

// MESSAGE_TYPE is the header naming the EventSub delivery kind (notification,
// verification, revocation).
const MESSAGE_TYPE = "Twitch-Eventsub-Message-Type"

// defaultWebhookListenAddress is where the EventSub HTTP listener binds. It must
// be reachable from the Traefik gateway container over the docker bridge:
// Traefik routes peanutbudderbot.com/eventsub -> http://172.19.0.1:8090, so
// binding only the bridge gateway keeps the port off public interfaces. Override
// with WEBHOOK_LISTEN_ADDRESS if the port or bridge subnet ever changes.
const defaultWebhookListenAddress = "172.19.0.1:8090"

// fallbackWebhookListenAddress is used only when the default bridge address is
// not present on this host (e.g. the gateway network is down or recreated), so
// the bot keeps receiving webhooks instead of silently losing them.
const fallbackWebhookListenAddress = "0.0.0.0:8090"

// eventSubMessageIDCacheSize bounds the EventSub delivery-id dedupe. Twitch
// retries reuse the same Twitch-Eventsub-Message-Id; deliveries older than
// overlayrelay.MaxMessageAge are rejected by timestamp anyway.
const eventSubMessageIDCacheSize = 4096

type EventSubSubscriptionResponse struct {
	Challenge    string               `json:"challenge,omitempty"`
	Subscription SubscriptionResponse `json:"subscription"`
	// Event is present on notification message - keep raw until needed
	Event     json.RawMessage   `json:"event,omitempty"`
	Transport map[string]string `json:"transport"`
	CreatedAt string            `json:"created_at"`
}

type SubscriptionResponse struct {
	Id        string            `json:"id"`
	Status    string            `json:"status"`
	Type      string            `json:"type"`
	Cost      int               `json:"cost"`
	Version   string            `json:"version"`
	Condition map[string]string `json:"condition"`
}

// NewWebhookListener starts the Twitch EventSub HTTP listener in the background.
// It returns once the server goroutine is launched so bot startup is not
// blocked; the server runs for the lifetime of the process.
func NewWebhookListener(bot *Bot) {
	addr, explicit := webhookListenAddress(bot.config)

	if bot.config.EventSubSecret == "" {
		log.Println("warning: TWITCH_EVENTSUB_SECRET is not set; eventsub signature verification will reject every request")
	}

	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.POST(
		api.TwitchWebhookSubscriptionRequest,
		newTwitchEventSubEndpoint(bot),
	)
	// core-api -> bot realtime commands, authenticated with the shared bot key.
	e.POST(
		api.PostBotJoinChannel,
		newJoinChannelEndpoint(bot),
		nivekmiddleware.NewHMACMiddleware("BOT_API_HMAC_KEY"),
	)
	e.POST(
		api.PostBotPartChannel,
		newPartChannelEndpoint(bot),
		nivekmiddleware.NewHMACMiddleware("BOT_API_HMAC_KEY"),
	)
	if bot.recentChat != nil {
		e.POST(
			api.PostBotRecentChat,
			newRecentChatEndpoint(bot),
			nivekmiddleware.NewHMACMiddleware("BOT_API_HMAC_KEY"),
		)
	}

	ln, err := listenWebhook(addr, fallbackWebhookListenAddress, !explicit)
	if err != nil {
		// Same outcome as before for an explicitly configured address: log and
		// keep the bot running without the listener.
		log.Printf("eventsub webhook listener stopped: %v", err)
		return
	}
	e.Listener = ln

	go func() {
		if err := e.Start(""); err != nil && err != http.ErrServerClosed {
			log.Printf("eventsub webhook listener stopped: %v", err)
		}
	}()

	log.Printf("eventsub webhook listener started on %s%s", ln.Addr(), api.TwitchWebhookSubscriptionRequest)
}

// webhookListenAddress returns the address the EventSub listener binds and
// whether it was set explicitly. An empty Config.WebhookListenAddress means the
// default bridge address, which may fall back (see listenWebhook).
func webhookListenAddress(cfg Config) (addr string, explicit bool) {
	if cfg.WebhookListenAddress != "" {
		return cfg.WebhookListenAddress, true
	}
	return defaultWebhookListenAddress, false
}

// listenWebhook binds addr. When allowFallback is set and addr cannot be bound
// (typically because the bridge IP is not assigned on this host), it logs a
// warning and binds fallback instead of failing.
func listenWebhook(addr, fallback string, allowFallback bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil || !allowFallback {
		return ln, err
	}
	log.Printf("warning: eventsub webhook listener could not bind default %s (%v); falling back to %s", addr, err, fallback)
	return net.Listen("tcp", fallback)
}

// newJoinChannelEndpoint lets core-api tell the bot to join a channel in
// realtime — e.g. a user who signs up while already live, whom EventSub's
// go-live transition would otherwise miss. Guarded by the shared HMAC
// middleware, so only core-api (holding BOT_API_HMAC_KEY) can trigger a join.
func newJoinChannelEndpoint(bot *Bot) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req struct {
			BroadcasterUserLogin string `json:"twitch_login"`
		}
		if err := c.Bind(&req); err != nil {
			log.Printf("join endpoint: failed to bind body: %s", err.Error())
			return c.NoContent(http.StatusBadRequest)
		}
		if req.BroadcasterUserLogin == "" {
			log.Printf("join endpoint: missing twitch_login")
			return c.NoContent(http.StatusBadRequest)
		}

		login := strings.ToLower(req.BroadcasterUserLogin)
		log.Printf("join endpoint: joining channel %s", login)
		bot.client.Join(login)

		return c.NoContent(http.StatusNoContent)
	}
}

// newPartChannelEndpoint lets core-api make the bot leave a channel in realtime
// when the broadcaster opts out from the website. Unlike !banish it posts
// nothing: core-api has already flipped bot_opt_in and removed the EventSub
// subscriptions, so this only clears the bot's in-memory/IRC presence.
// Permanent home channels are never left.
func newPartChannelEndpoint(bot *Bot) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req struct {
			BroadcasterUserLogin string `json:"twitch_login"`
		}
		if err := c.Bind(&req); err != nil {
			log.Printf("part endpoint: failed to bind body: %s", err.Error())
			return c.NoContent(http.StatusBadRequest)
		}
		if req.BroadcasterUserLogin == "" {
			log.Printf("part endpoint: missing twitch_login")
			return c.NoContent(http.StatusBadRequest)
		}

		login := strings.ToLower(req.BroadcasterUserLogin)
		if bot.isPermanentChannel(login) {
			log.Printf("part endpoint: refusing to leave permanent channel %s", login)
			return c.NoContent(http.StatusConflict)
		}

		log.Printf("part endpoint: leaving channel %s", login)
		bot.client.Depart(login)
		bot.setLive(login, false)
		bot.untrackChannel(login)

		return c.NoContent(http.StatusNoContent)
	}
}

func newTwitchEventSubEndpoint(bot *Bot) echo.HandlerFunc {
	return newTwitchEventSubEndpointWithDispatcher(bot,
		newChatDispatcher(chatDispatchWorkers, chatDispatchQueueSize, bot.handleWebhookMessage))
}

func newTwitchEventSubEndpointWithDispatcher(bot *Bot, chat *chatDispatcher) echo.HandlerFunc {
	seenIDs := newMessageIDCache(eventSubMessageIDCacheSize)
	secret := bot.config.EventSubSecret

	return func(c echo.Context) error {

		body, err := io.ReadAll(c.Request().Body)
		if err != nil {
			log.Printf("failed to read eventsub body: %v", err)
			return c.NoContent(http.StatusBadRequest)
		}
		// Restore body in case anything else reads it later.
		c.Request().Body = io.NopCloser(bytes.NewReader(body))

		if !twitchsig.Verify(c.Request().Header, body, secret) {
			return c.NoContent(http.StatusForbidden)
		}
		// A valid signature proves authenticity, not freshness: reject captured
		// deliveries replayed outside Twitch's 10-minute window.
		if overlayrelay.IsStale(c.Request().Header, time.Now().UTC(), overlayrelay.MaxMessageAge) {
			return c.NoContent(http.StatusForbidden)
		}

		var notification EventSubSubscriptionResponse
		if err := c.Bind(&notification); err != nil {
			log.Printf("failed to parse webhook subscription response: %s", err.Error())
			return c.NoContent(http.StatusBadRequest)
		}

		// Drop redelivered notifications/revocations (same message id) with a
		// 2xx so Twitch stops retrying. The verification challenge is idempotent
		// and always answered so a retried handshake still succeeds.
		if c.Request().Header.Get(MESSAGE_TYPE) != MESSAGE_TYPE_VERIFICATION &&
			seenIDs.seen(c.Request().Header.Get(twitchsig.HeaderMessageID)) {
			return c.NoContent(http.StatusNoContent)
		}

		if MESSAGE_TYPE_NOTIFICATION == c.Request().Header.Get(MESSAGE_TYPE) {
			log.Printf("[WEBHOOK] type=%s", notification.Subscription.Type)

			switch notification.Subscription.Type {
			case "stream.online":
				handleGoLive(bot, &notification)

			case "stream.offline":
				handleGoOffline(bot, &notification)

			case "channel.chat.message":
				// Queue for a worker and ACK immediately so slow command
				// handlers (core-api round trips) never delay the 204.
				n := notification
				chat.enqueue(&n)

			default:
				log.Printf("unrecognized webhook: %+v", notification)
			}

			return c.NoContent(http.StatusNoContent)
		}

		if MESSAGE_TYPE_VERIFICATION == c.Request().Header.Get(MESSAGE_TYPE) {
			return c.String(http.StatusOK, notification.Challenge)
		}

		if MESSAGE_TYPE_REVOCATION == c.Request().Header.Get(MESSAGE_TYPE) {
			log.Printf("eventsub %s notifications revoked: reason=%s condition=%v",
				notification.Subscription.Type,
				notification.Subscription.Status,
				notification.Subscription.Condition,
			)
			// A revoked channel.chat.message subscription means the bot lost
			// chat-read (de-modded or channel:bot de-authorized), so drop the
			// in-memory flag — the next command there resumes the "mod me" nudge.
			if notification.Subscription.Type == chatReadSubType {
				if bid := notification.Subscription.Condition["broadcaster_user_id"]; bid != "" {
					bot.setChannelPrivsByID(bid, false)
					log.Printf("chat-read privs: revoked for broadcaster_id=%s", bid)
				}
			}
			return c.NoContent(http.StatusNoContent)
		}

		return c.NoContent(http.StatusBadRequest)
	}
}

func handleGoLive(bot *Bot, notification *EventSubSubscriptionResponse) {
	var event struct {
		Id                   string `json:"id"`
		BroadcasterUserId    string `json:"broadcaster_user_id"`
		BroadcasterUserLogin string `json:"broadcaster_user_login"`
		BroadcasterUserName  string `json:"broadcaster_user_name"`
		Type                 string `json:"type"`
		StartedAt            string `json:"started_at"`
	}

	if err := json.Unmarshal(notification.Event, &event); err != nil {
		log.Printf("failed to unmarshal stream.online notification event %+v, %s", notification, err.Error())
		return
	}

	// A banished channel keeps its stream.online subscription on Twitch's side, so
	// we must not blindly rejoin on go-live. Permanent home channels and channels
	// already tracked in-memory are always fine. For anything else — which is
	// either a brand-new opted-in user (offline signup we haven't seen yet) or a
	// banished/opted-out channel — the authoritative signal is the DB bot_opt_in
	// flag, so ask core-api. Fail open (join) on error so a core-api blip can't
	// drop a legitimate go-live.
	login := strings.ToLower(event.BroadcasterUserLogin)
	if !bot.isPermanentChannel(login) && !bot.isTrackedChannel(login) {
		optedIn, err := bot.coreAPI.IsChannelOptedIn(login)
		if err != nil {
			log.Printf("[GOLIVE] opt-in check failed for %s, joining anyway: %v", login, err)
		} else if !optedIn {
			log.Printf("[GOLIVE] ignoring go-live for banished/opted-out channel %s", login)
			return
		}
	}

	// Mark the channel live so the promo scheduler starts its clock.
	bot.setLive(event.BroadcasterUserLogin, true)

	// Synchronous: this mints the fresh per-stream key in users.stream_key, and
	// fetchAutoShoutChatters below filters on it — so it must land first.
	updateState(bot, &event.BroadcasterUserLogin, true)
	bot.client.Join(event.BroadcasterUserLogin)
	// Announce only on a genuine go-live webhook, not on boot-from-state joins.
	bot.say(event.BroadcasterUserId, "p nut budder is here!")
	// Fresh stream: reset per-stream tickers
	bot.fetchAutoShoutChatters(&event.BroadcasterUserId, &event.BroadcasterUserLogin)
	// Pull this channel's custom commands for the fresh stream so its per-channel
	// triggers respond while it's live.
	go bot.loadCustomCommands(event.BroadcasterUserId, event.BroadcasterUserLogin)
	go bot.loadStalkTarget(event.BroadcasterUserLogin)
	// reset every chatter's per-stream !dad allotment.
	bot.startDadStream(event.BroadcasterUserLogin, event.StartedAt)
	// Announce the go-live in Discord (no-op if DISCORD_WEBHOOK_URL is unset).
	go notifyDiscordGoLive(bot.config.DiscordWebhookURL, event.BroadcasterUserName, event.BroadcasterUserLogin)
	log.Printf("[WEBHOOK] %s is now live!", event.BroadcasterUserLogin)
}

func handleGoOffline(bot *Bot, notification *EventSubSubscriptionResponse) {
	var event struct {
		Id                   string `json:"id"`
		BroadcasterUserId    string `json:"broadcaster_user_id"`
		BroadcasterUserLogin string `json:"broadcaster_user_login"`
		BroadcasterUserName  string `json:"broadcaster_user_name"`
	}

	if err := json.Unmarshal(notification.Event, &event); err != nil {
		log.Printf("failed to unmarshal stream.offline notification event %+v, %s", notification, err.Error())
		return
	}

	// Mark the channel offline so the promo scheduler stops posting to it.
	bot.setLive(event.BroadcasterUserLogin, false)

	go updateState(bot, &event.BroadcasterUserLogin, false)
	// Never leave the permanent home channels, even when they go offline.
	if !bot.isPermanentChannel(event.BroadcasterUserLogin) {
		bot.client.Depart(strings.ToLower(event.BroadcasterUserLogin))
	}
	// Stream over: drop this channel's !dad counters (event-driven cleanup).
	bot.endDadStream(event.BroadcasterUserLogin)
	// Custom commands are a live-stream feature; drop them so an offline channel
	// stops responding and the map stays bounded to live channels.
	bot.dropCustomCommands(event.BroadcasterUserLogin)
	// !stalk watches are a live-stream feature; drop them so an offline
	// channel stops recording the target and the map stays bounded to live
	// channels. Reloaded from core-api on the next go-live if still configured.
	bot.dropStalkTarget(event.BroadcasterUserLogin)
	log.Printf("[WEBHOOK] %s is now offline", event.BroadcasterUserLogin)
}

func updateState(bot *Bot, broadcasterUserLogin *string, isLive bool) {
	if err := bot.coreAPI.PushState(broadcasterUserLogin, isLive); err != nil {
		log.Printf("failed to push Broadcaster State update for broadcaster: %s - %s", *broadcasterUserLogin, err.Error())
	}
}
