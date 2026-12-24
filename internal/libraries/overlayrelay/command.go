package overlayrelay

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Chat commands for the overlay. The bot decides whether a chat message is an
// overlay command and may run (twitchbot/cmd_overlay.go); core-api only turns
// the result into a MsgCommand frame and hands it to the overlay that is
// connected right now (Registry.PushEphemeral). Nothing here is stored: a
// command is a request to do something now, so one that finds no overlay is
// dropped, never replayed.

// Limits on a CommandRequest. Twitch logins and display names are at most 25
// characters and a chat line at most 500; these only bound what one bot call
// can put on an overlay's socket.
const (
	MaxCommandArgs    = 10
	MaxCommandArgLen  = 100 // runes
	maxCommandIDLen   = 64
	maxCommandUserLen = 64 // runes, login and display name
)

// ErrInvalidCommand is wrapped by every ValidateCommandRequest failure. The
// message is safe to return in a 400 body.
var ErrInvalidCommand = errors.New("invalid command")

var (
	commandNamePattern  = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
	commandColorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

// CommandRequest is the body of POST /bot/overlay/command: one chat command
// the bot has already recognised and allowed.
type CommandRequest struct {
	ChannelTwitchID string `json:"channel_twitch_id"`
	// Command is the canonical name: lowercase, no "!", aliases resolved.
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	UserID        string   `json:"user_id"`
	UserLogin     string   `json:"user_login"`
	UserName      string   `json:"user_name"`
	UserColor     string   `json:"user_color"`
	IsMod         bool     `json:"is_mod"`
	IsBroadcaster bool     `json:"is_broadcaster"`
}

// CommandResponse is the response of POST /bot/overlay/command. Delivered is
// false when no overlay was connected (or it was too far behind) and the
// command was dropped. That is a normal outcome, not an error.
type CommandResponse struct {
	Delivered bool `json:"delivered"`
}

// CommandPayload is the body of a MsgCommand frame, flattened into the frame
// next to "type". Every field is always present. This is a contract with the
// overlay client (docs/OVERLAY_RELAY.md): keep the field names stable.
//
// UserColor is the chatter's "#RRGGBB" name colour, or "" when they never set
// one. IsMod is the moderator badge, so it is false for the broadcaster. TS is
// when core-api sent the command, RFC 3339 in UTC.
type CommandPayload struct {
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	UserID        string   `json:"user_id"`
	UserLogin     string   `json:"user_login"`
	UserName      string   `json:"user_name"`
	UserColor     string   `json:"user_color"`
	IsMod         bool     `json:"is_mod"`
	IsBroadcaster bool     `json:"is_broadcaster"`
	TS            string   `json:"ts"`
}

type invalidCommand string

func (e invalidCommand) Error() string { return string(e) }
func (e invalidCommand) Unwrap() error { return ErrInvalidCommand }

// ValidateCommandRequest checks the shape of a request. It does not know which
// commands exist: that list lives in the bot, so adding one needs no core-api
// change.
func ValidateCommandRequest(r CommandRequest) error {
	switch {
	case strings.TrimSpace(r.ChannelTwitchID) == "":
		return invalidCommand("channel_twitch_id required")
	case len(r.ChannelTwitchID) > maxCommandIDLen:
		return invalidCommand("channel_twitch_id too long")
	case !commandNamePattern.MatchString(r.Command):
		return invalidCommand("command must be 1-25 lowercase letters, digits or underscores")
	case len(r.Args) > MaxCommandArgs:
		return invalidCommand("too many args")
	case strings.TrimSpace(r.UserID) == "":
		return invalidCommand("user_id required")
	case len(r.UserID) > maxCommandIDLen:
		return invalidCommand("user_id too long")
	case strings.TrimSpace(r.UserLogin) == "":
		return invalidCommand("user_login required")
	case utf8.RuneCountInString(r.UserLogin) > maxCommandUserLen:
		return invalidCommand("user_login too long")
	case utf8.RuneCountInString(r.UserName) > maxCommandUserLen:
		return invalidCommand("user_name too long")
	case r.UserColor != "" && !commandColorPattern.MatchString(r.UserColor):
		return invalidCommand("user_color must be #RRGGBB or empty")
	}
	for _, arg := range r.Args {
		if utf8.RuneCountInString(arg) > MaxCommandArgLen {
			return invalidCommand("arg too long")
		}
	}
	return nil
}

// CommandFrame builds the MsgCommand frame for a validated request. It has no
// seq and no event, so it cannot move an overlay's cursor.
func CommandFrame(r CommandRequest, now time.Time) ServerFrame {
	name := r.UserName
	if strings.TrimSpace(name) == "" {
		name = r.UserLogin
	}
	return ServerFrame{Type: MsgCommand, CommandPayload: &CommandPayload{
		Command:       r.Command,
		Args:          append([]string{}, r.Args...), // never null on the wire
		UserID:        r.UserID,
		UserLogin:     r.UserLogin,
		UserName:      name,
		UserColor:     r.UserColor,
		IsMod:         r.IsMod,
		IsBroadcaster: r.IsBroadcaster,
		TS:            now.UTC().Format(time.RFC3339),
	}}
}
