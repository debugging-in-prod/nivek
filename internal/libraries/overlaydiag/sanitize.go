package overlaydiag

import (
	"regexp"
	"strings"
)

// Redacted replaces every secret the sanitizer finds.
const Redacted = "[REDACTED]"

// redactions run in order. The overlay already strips channel names, usernames
// and secrets before uploading; this is defense in depth for anything it
// missed, so it errs towards redacting too much. Every replacement leaves the
// text in a form the same rule no longer matches, so Sanitize is idempotent.
var redactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Overlay device tokens (overlayrelay.TokenPrefix + base64url).
	{regexp.MustCompile(`rsov_[A-Za-z0-9_\-]+`), "rsov_" + Redacted},
	// Twitch IRC-style OAuth tokens.
	{regexp.MustCompile(`(?i)\boauth:[A-Za-z0-9_\-]+`), "oauth:" + Redacted},
	// JWTs (header.payload.signature, header starts with base64 '{"').
	{regexp.MustCompile(`eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*`), Redacted},
	// Authorization header values, with or without a scheme.
	{regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic|token|oauth)\s+)?[^\s"',;&]+`), "${1}" + Redacted},
	// Bare bearer credentials.
	{regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9\-._~+/]+=*`), "${1} " + Redacted},
	// key=value / key: value / "key": "value" pairs whose key names a secret,
	// including prefixed keys (obs_password, twitch_client_secret,
	// device_token, refresh_token, ...). The value stops at whitespace, a
	// quote, or a separator, which covers query strings and JSON.
	{regexp.MustCompile(`(?i)\b((?:[a-z0-9]+[_\-])*(?:access_token|refresh_token|id_token|token|client_secret|secret|password|passwd|pwd|api[_\-]?key|cookie))(["']?\s*[:=]\s*["']?)([^\s"'&,;}]+)`), "${1}${2}" + Redacted},
}

// Sanitize redacts anything in s that looks like a credential, and makes the
// text safe to store: invalid UTF-8 is replaced and NUL bytes (which Postgres
// TEXT rejects) are removed.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\x00", "")
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}
