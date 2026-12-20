package overlaydiag

import (
	"regexp"
	"strings"
)

// Redacted replaces every secret the sanitizer finds.
const Redacted = "[REDACTED]"

// secretKey matches a key name that names a secret, including prefixed keys
// (obs_password, twitch_client_secret, device_token, refresh_token,
// auth_token, Set-Cookie, ...). It is the first capture group of every
// key/value rule below.
const secretKey = `(?i)\b((?:[a-z0-9]+[_\-])*(?:access_token|refresh_token|id_token|token|client_secret|secret|password|passwd|pwd|api[_\-]?key|cookie|stream[_\-]?key|private[_\-]?key|auth|credential))`

// cookieKey matches Cookie / Set-Cookie (and prefixed variants) as group 1.
const cookieKey = `(?i)\b((?:[a-z0-9]+[_\-])*cookie)`

// redactions run in order. The overlay already strips channel names, usernames
// and secrets before uploading; this is defense in depth for anything it
// missed, so it errs towards redacting too much. Every replacement leaves the
// text in a form the same rule (and every later rule) maps to itself, so
// Sanitize is idempotent.
var redactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// PEM private key blocks (-----BEGIN [RSA |EC |ENCRYPTED |...]PRIVATE
	// KEY-----) and PGP private key blocks (-----BEGIN PGP PRIVATE KEY
	// BLOCK-----), which span several lines: redact from BEGIN through END so
	// no body line stays visible. A BEGIN with no END (truncated text) is
	// redacted to the end of the text.
	{regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`), Redacted},
	{regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*`), Redacted},
	// Overlay device tokens (overlayrelay.TokenPrefix + base64url).
	{regexp.MustCompile(`rsov_[A-Za-z0-9_\-]+`), "rsov_" + Redacted},
	// Bare Twitch stream keys.
	{regexp.MustCompile(`\blive_[0-9]+_[A-Za-z0-9]+`), "live_" + Redacted},
	// Twitch IRC-style OAuth tokens.
	{regexp.MustCompile(`(?i)\boauth:[A-Za-z0-9_\-]+`), "oauth:" + Redacted},
	// JWTs (header.payload.signature, header starts with base64 '{"').
	{regexp.MustCompile(`eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*`), Redacted},
	// Authorization header values, with or without a scheme.
	{regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic|token|oauth)\s+)?[^\s"',;&]+`), "${1}" + Redacted},
	// Bare bearer credentials.
	{regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9\-._~+/]+=*`), "${1} " + Redacted},
	// Secret key with an opening quote whose value runs into another secret
	// key that opens the same quote before any closing quote on the line
	// (password="a b token="c"): the first value is unterminated, so the
	// closed-quote rules below would take the later key's opening quote as
	// its closing one and leave the later value visible. Redact to the end of
	// the line instead (a lone \r ends the line too).
	{regexp.MustCompile(secretKey + `(["']?\s*[:=]\s*")(?:[^"\\\r\n]|\\[^\r\n])*?` + secretKey + `["']?\s*[:=]\s*"[^\r\n]*`), "${1}${2}" + Redacted},
	{regexp.MustCompile(secretKey + `(["']?\s*[:=]\s*')(?:[^'\\\r\n]|\\[^\r\n])*?` + secretKey + `["']?\s*[:=]\s*'[^\r\n]*`), "${1}${2}" + Redacted},
	// Secret key with a double- or single-quoted value: redact everything up
	// to the closing quote, spaces and escaped quotes included.
	{regexp.MustCompile(secretKey + `(["']?\s*[:=]\s*")(?:[^"\\\r\n]|\\.)+"`), "${1}${2}" + Redacted + `"`},
	{regexp.MustCompile(secretKey + `(["']?\s*[:=]\s*')(?:[^'\\\r\n]|\\.)+'`), "${1}${2}" + Redacted + `'`},
	// Secret key with an opening quote but no closing quote before the end of
	// the line (truncated or malformed): redact from the quote to the end of
	// the line, so a value with spaces isn't left partly visible. Runs after
	// the closed-quote rules, which already consumed every terminated value.
	// The line ends at \n, \r\n, a lone \r, or the end of the text; a \r is
	// kept.
	{regexp.MustCompile(`(?m)` + secretKey + `(["']?\s*[:=]\s*")(?:[^"\\\r\n]|\\[^\r\n])+\\?(\r|$)`), "${1}${2}" + Redacted + "${3}"},
	{regexp.MustCompile(`(?m)` + secretKey + `(["']?\s*[:=]\s*')(?:[^'\\\r\n]|\\[^\r\n])+\\?(\r|$)`), "${1}${2}" + Redacted + "${3}"},
	// Cookie / Set-Cookie with an unquoted value: the value holds several
	// ";"-separated pairs and attributes, so redact to the end of the line.
	{regexp.MustCompile(cookieKey + `(["']?\s*[:=]\s*)[^\s"'][^\r\n]*`), "${1}${2}" + Redacted},
	// Remaining key=value / key: value / "key": value pairs whose key names a
	// secret. The value stops at whitespace, a quote, or a separator, which
	// covers query strings and JSON.
	{regexp.MustCompile(secretKey + `(["']?\s*[:=]\s*["']?)([^\s"'&,;}]+)`), "${1}${2}" + Redacted},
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
