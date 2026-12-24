package overlaytwitch

import (
	"fmt"
	"time"
)

// Code is a machine-readable failure reason. Codes are part of the HTTP
// contract (docs/OVERLAY_API.md): the overlay branches on them.
type Code string

const (
	CodeInvalidRequest      Code = "invalid_request"
	CodeReauthRequired      Code = "twitch_reauth_required"
	CodeMissingScope        Code = "missing_twitch_scope"
	CodeForbidden           Code = "twitch_forbidden"
	CodeRewardNotManageable Code = "reward_not_manageable"
	CodeUserNotFound        Code = "user_not_found"
	CodeNotFound            Code = "twitch_not_found"
	CodeRejected            Code = "twitch_rejected"
	CodeConflict            Code = "twitch_conflict"
	CodeMessageDropped      Code = "message_dropped"
	CodeRateLimited         Code = "twitch_rate_limited"
	CodeUnavailable         Code = "twitch_unavailable"
)

// Error is a failure the overlay is told about. Message is safe to show the
// streamer; the wrapped cause is for the server log only. Any other error
// type from this package is internal.
type Error struct {
	Code    Code
	Message string
	// Scope is the scope the broadcaster has not granted (CodeMissingScope).
	Scope string
	// RetryAfter is how long to wait (CodeRateLimited), 0 when unknown.
	RetryAfter time.Duration

	cause error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.cause }

func invalid(msg string) error { return &Error{Code: CodeInvalidRequest, Message: msg} }

func reauthRequired(cause error) error {
	return &Error{
		Code:    CodeReauthRequired,
		Message: "sign in with Twitch again at peanutbudderbot.com",
		cause:   cause,
	}
}

func missingScope(scope string) error {
	return &Error{
		Code:    CodeMissingScope,
		Message: "a Twitch permission is missing; sign in with Twitch again at peanutbudderbot.com",
		Scope:   scope,
	}
}

func unavailable(cause error) error {
	return &Error{Code: CodeUnavailable, Message: "Twitch is unavailable; try again later", cause: cause}
}
