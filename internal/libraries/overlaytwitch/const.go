// Package overlaytwitch makes the overlay's outbound Twitch calls on the
// broadcaster's behalf: user, chat color and live-stream lookups, chat
// messages and announcements, shoutouts, raids, the stream title and custom
// channel point rewards.
//
// Calls use the user access token the broadcaster granted at sign-in. The
// token pair is stored sealed (seal.go), refreshed automatically (grant.go)
// and never leaves this package. HTTP contract: docs/OVERLAY_API.md.
package overlaytwitch

import "time"

// TableUserToken holds one sealed Twitch token pair per user.
const TableUserToken = "nivek.twitch_user_token"

// Twitch OAuth scopes the calls need. Lookups (users, colors, streams) need a
// token but no scope.
const (
	ScopeChatWrite         = "user:write:chat"
	ScopeAnnouncements     = "moderator:manage:announcements"
	ScopeShoutouts         = "moderator:manage:shoutouts"
	ScopeRaids             = "channel:manage:raids"
	ScopeBroadcast         = "channel:manage:broadcast"
	ScopeRedemptionsRead   = "channel:read:redemptions"
	ScopeRedemptionsManage = "channel:manage:redemptions"
)

// RequiredScopes returns every scope this package needs. Sign-in must request
// all of them (tested in endpoints/user/auth).
func RequiredScopes() []string {
	return []string{
		ScopeChatWrite, ScopeAnnouncements, ScopeShoutouts, ScopeRaids,
		ScopeBroadcast, ScopeRedemptionsRead, ScopeRedemptionsManage,
	}
}

// Limits. MaxTitleLen, MaxRewardTitleLen and MaxStreamIDs are Twitch's own;
// MaxMessageLen is nivek's cap for any chat line (docs/standards/merge-criteria.md).
const (
	MaxMessageLen     = 450
	MaxTitleLen       = 140
	MaxRewardTitleLen = 45
	MaxStreamIDs      = 100
)

const (
	// refreshMargin renews a token this long before it expires, so a call
	// started with it does not outlive it.
	refreshMargin = 5 * time.Minute
	// httpTimeout bounds each request to Twitch.
	httpTimeout = 8 * time.Second

	defaultHelixURL = "https://api.twitch.tv/helix"
	defaultTokenURL = "https://id.twitch.tv/oauth2/token"

	// maxResponseBytes bounds a Twitch response body (100 streams or 50
	// rewards are far below it).
	maxResponseBytes = 1 << 20
	// maxErrorMessage is the most runes of a Twitch error message passed on.
	maxErrorMessage = 300
)

// User is a Twitch user profile.
type User struct {
	ID              string `json:"id"`
	Login           string `json:"login"`
	DisplayName     string `json:"display_name"`
	Type            string `json:"type"`
	BroadcasterType string `json:"broadcaster_type"`
	Description     string `json:"description"`
	ProfileImageURL string `json:"profile_image_url"`
	OfflineImageURL string `json:"offline_image_url"`
	CreatedAt       string `json:"created_at"`
}

// UserColor is a user's chat name color, "" when they never picked one.
type UserColor struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
	Color     string `json:"color"`
}

// Stream is one live stream. ThumbnailURL keeps Twitch's literal {width} and
// {height} placeholders.
type Stream struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	UserLogin    string `json:"user_login"`
	UserName     string `json:"user_name"`
	GameID       string `json:"game_id"`
	GameName     string `json:"game_name"`
	Type         string `json:"type"`
	Title        string `json:"title"`
	ViewerCount  int    `json:"viewer_count"`
	StartedAt    string `json:"started_at"`
	Language     string `json:"language"`
	ThumbnailURL string `json:"thumbnail_url"`
}

// SentMessage is a chat message Twitch accepted, with the text as sent.
type SentMessage struct {
	MessageID string `json:"message_id"`
	Message   string `json:"message"`
}

// SentAnnouncement is an announcement Twitch accepted, with the text as sent.
type SentAnnouncement struct {
	Message string `json:"message"`
	Color   string `json:"color"`
}

// Raid is a raid Twitch accepted.
type Raid struct {
	ToBroadcasterID string `json:"to_broadcaster_id"`
	CreatedAt       string `json:"created_at"`
}

// RewardImage is a reward icon in three sizes.
type RewardImage struct {
	URL1x string `json:"url_1x"`
	URL2x string `json:"url_2x"`
	URL4x string `json:"url_4x"`
}

// RewardMaxPerStream limits redemptions per stream.
type RewardMaxPerStream struct {
	IsEnabled    bool `json:"is_enabled"`
	MaxPerStream int  `json:"max_per_stream"`
}

// RewardMaxPerUserPerStream limits redemptions per viewer per stream.
type RewardMaxPerUserPerStream struct {
	IsEnabled           bool `json:"is_enabled"`
	MaxPerUserPerStream int  `json:"max_per_user_per_stream"`
}

// RewardGlobalCooldown is the pause between redemptions.
type RewardGlobalCooldown struct {
	IsEnabled             bool `json:"is_enabled"`
	GlobalCooldownSeconds int  `json:"global_cooldown_seconds"`
}

// Reward is a custom channel point reward. The overlay shows every field and
// saves rewards to disk in this shape. Image is nil when the broadcaster
// uploaded none; the last two fields are nil unless live / cooling down.
type Reward struct {
	BroadcasterID                     string                    `json:"broadcaster_id"`
	BroadcasterLogin                  string                    `json:"broadcaster_login"`
	BroadcasterName                   string                    `json:"broadcaster_name"`
	ID                                string                    `json:"id"`
	Title                             string                    `json:"title"`
	Prompt                            string                    `json:"prompt"`
	Cost                              int                       `json:"cost"`
	Image                             *RewardImage              `json:"image"`
	DefaultImage                      RewardImage               `json:"default_image"`
	BackgroundColor                   string                    `json:"background_color"`
	IsEnabled                         bool                      `json:"is_enabled"`
	IsUserInputRequired               bool                      `json:"is_user_input_required"`
	MaxPerStreamSetting               RewardMaxPerStream        `json:"max_per_stream_setting"`
	MaxPerUserPerStreamSetting        RewardMaxPerUserPerStream `json:"max_per_user_per_stream_setting"`
	GlobalCooldownSetting             RewardGlobalCooldown      `json:"global_cooldown_setting"`
	IsPaused                          bool                      `json:"is_paused"`
	IsInStock                         bool                      `json:"is_in_stock"`
	ShouldRedemptionsSkipRequestQueue bool                      `json:"should_redemptions_skip_request_queue"`
	RedemptionsRedeemedCurrentStream  *int                      `json:"redemptions_redeemed_current_stream"`
	CooldownExpiresAt                 *string                   `json:"cooldown_expires_at"`
}

// RewardUpdate changes a reward; nil fields stay as they are.
type RewardUpdate struct {
	IsEnabled *bool   `json:"is_enabled,omitempty"`
	Title     *string `json:"title,omitempty"`
}
