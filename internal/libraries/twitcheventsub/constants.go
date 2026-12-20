package twitcheventsub

import (
	"net/http"
	"strings"
	"time"
)

const (
	tokenURL                 = "https://id.twitch.tv/oauth2/token"
	eventSubSubscriptionsURL = "https://api.twitch.tv/helix/eventsub/subscriptions"
	streamsURL               = "https://api.twitch.tv/helix/streams"
	TwitchUsersURL           = "https://api.twitch.tv/helix/users"
	defaultHTTPTimeout       = 10 * time.Second
	// Refresh a minute early so we don't race the exact expiry second.
	appTokenExpirySkew = time.Minute
	HttpTimeout        = 10 * time.Second

	// StatusEnabled is the only healthy EventSub subscription status; any other
	// value (webhook_callback_verification_failed, notification_failures_exceeded,
	// authorization_revoked, …) means Twitch will not deliver notifications.
	StatusEnabled = "enabled"

	// DefaultBotUserID is the Twitch user id of the chat bot (peanutbudderbot).
	// It is used when Config.BotUserID is empty.
	DefaultBotUserID = "1322716097"
)

// Config holds Twitch app credentials and EventSub transport settings.
type Config struct {
	ClientID          string
	ClientSecret      string
	EventSubSecret    string
	CallbackURL       string // defaults to DefaultCallbackURL
	HTTPClientTimeout time.Duration
	// BotUserID is the chat bot's Twitch user id, used as the user_id condition
	// of channel.chat.message subscriptions. Empty means DefaultBotUserID.
	BotUserID string
}

// botUserID returns BotUserID, or DefaultBotUserID when it is empty.
func (c Config) botUserID() string {
	if id := strings.TrimSpace(c.BotUserID); id != "" {
		return id
	}
	return DefaultBotUserID
}

// EventSubSubscription is one subscription as returned by Get EventSub
// Subscriptions. Only the fields we audit are decoded.
type EventSubSubscription struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Type      string `json:"type"`
	Version   string `json:"version"`
	Condition struct {
		BroadcasterUserID string `json:"broadcaster_user_id"`
		// ToBroadcasterUserID is set only on channel.raid subscriptions for
		// incoming raids, which carry no broadcaster_user_id.
		ToBroadcasterUserID string `json:"to_broadcaster_user_id"`
	} `json:"condition"`
	Transport struct {
		Method   string `json:"method"`
		Callback string `json:"callback"`
	} `json:"transport"`
	CreatedAt string `json:"created_at"`
}

// OwnerUserID returns the broadcaster a subscription belongs to: the
// condition's broadcaster_user_id, or to_broadcaster_user_id for an incoming
// channel.raid subscription, whose condition has no broadcaster_user_id. It is
// "" for a subscription with neither (such as an outgoing raid subscription
// keyed on from_broadcaster_user_id).
func (s EventSubSubscription) OwnerUserID() string {
	if s.Condition.BroadcasterUserID != "" {
		return s.Condition.BroadcasterUserID
	}
	return s.Condition.ToBroadcasterUserID
}

type subscriptionPayload struct {
	Type      string `json:"type"`
	Version   string `json:"version"`
	Condition struct {
		// BroadcasterUserID is omitempty only for channel.raid, whose condition
		// carries exactly one of from/to_broadcaster_user_id instead. Every
		// other Subscribe* rejects an empty broadcaster id before building the
		// payload, so their requests are unchanged.
		BroadcasterUserID   string  `json:"broadcaster_user_id,omitempty"`
		UserId              *string `json:"user_id,omitempty"`
		ModeratorUserID     string  `json:"moderator_user_id,omitempty"`
		ToBroadcasterUserID string  `json:"to_broadcaster_user_id,omitempty"`
	} `json:"condition"`
	Transport struct {
		Method   string `json:"method"`
		Callback string `json:"callback"`
		Secret   string `json:"secret"`
	} `json:"transport"`
}

// SubscribeResult is the Helix response for one create-subscription call.
type SubscribeResult struct {
	StatusCode int
	Body       []byte
}

// AlreadyExists reports whether Helix indicated the subscription is already present (409).
func (r SubscribeResult) AlreadyExists() bool {
	return r.StatusCode == http.StatusConflict
}

// OK reports 202 Accepted or 200 OK.
func (r SubscribeResult) OK() bool {
	return r.StatusCode == http.StatusAccepted || r.StatusCode == http.StatusOK
}
