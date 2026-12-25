package overlayrelay

import (
	"errors"
	"strings"
	"time"
)

// Chat activity for the overlay. The bot scores how busy a channel's chat
// is (twitchbot/chat_activity.go); core-api only checks the numbers, turns them
// into a MsgChatActivity frame and hands it to the overlay that is connected
// right now (Registry.PushEphemeral). Nothing here is stored or replayed: an old
// level is worth nothing, the next frame replaces it.

const (
	// DefaultActivityTarget is the chat rate, in counted messages per minute,
	// that fills the overlay's temperature widget (level 1).
	DefaultActivityTarget = 20
	// MaxActivityMsgsPerMin bounds msgs_per_min and target. The bot stops
	// counting there too, which also bounds its memory per channel.
	MaxActivityMsgsPerMin = 10000
)

// ErrInvalidActivity is wrapped by every ValidateActivityRequest failure. The
// message is safe to return in a 400 body.
var ErrInvalidActivity = errors.New("invalid activity")

type invalidActivity string

func (e invalidActivity) Error() string { return string(e) }
func (e invalidActivity) Unwrap() error { return ErrInvalidActivity }

// ActivityPayload is the body of a MsgChatActivity frame, flattened into the
// frame next to "type" and "ts" (ServerFrame.TS). Every field is always present.
// This is a contract with the overlay client (docs/OVERLAY_RELAY.md): keep the
// field names stable.
type ActivityPayload struct {
	// Level is MsgsPerMin / Target, capped at 1.
	Level      float64 `json:"level"`
	MsgsPerMin float64 `json:"msgs_per_min"`
	Target     float64 `json:"target"`
	// Triggered is true on exactly one frame per trigger.
	Triggered bool `json:"triggered"`
	// Cooldown is true from the trigger until another one is possible.
	Cooldown bool `json:"cooldown"`
	// Live false tells the overlay to show level 0. The bot always sends true,
	// also while the stream is offline.
	Live bool `json:"live"`
}

// ActivityRequest is the body of POST /bot/overlay/activity.
type ActivityRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
	ActivityPayload
}

// ActivityResponse is the response of POST /bot/overlay/activity. Delivered is
// false when no overlay took the frame. That is a normal outcome, not an error.
type ActivityResponse struct {
	Delivered bool `json:"delivered"`
}

// ValidateActivityRequest checks the ranges of a request, and that an offline
// channel reports no activity.
func ValidateActivityRequest(r ActivityRequest) error {
	switch {
	case strings.TrimSpace(r.ChannelTwitchID) == "":
		return invalidActivity("channel_twitch_id required")
	case len(r.ChannelTwitchID) > maxCommandIDLen:
		return invalidActivity("channel_twitch_id too long")
	case !(r.Level >= 0 && r.Level <= 1): // written so NaN fails too
		return invalidActivity("level must be between 0 and 1")
	case !(r.MsgsPerMin >= 0 && r.MsgsPerMin <= MaxActivityMsgsPerMin):
		return invalidActivity("msgs_per_min out of range")
	case !(r.Target > 0 && r.Target <= MaxActivityMsgsPerMin):
		return invalidActivity("target out of range")
	case !r.Live && (r.Level != 0 || r.MsgsPerMin != 0 || r.Triggered):
		return invalidActivity("an offline channel must have no activity")
	}
	return nil
}

// ActivityFrame builds the MsgChatActivity frame for a validated request. It has
// no seq and no event, so it cannot move an overlay's cursor.
func ActivityFrame(r ActivityRequest, now time.Time) ServerFrame {
	payload := r.ActivityPayload
	return ServerFrame{Type: MsgChatActivity, ActivityPayload: &payload, TS: now.UTC().Format(time.RFC3339)}
}
