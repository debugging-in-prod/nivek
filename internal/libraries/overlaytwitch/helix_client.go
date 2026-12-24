package overlaytwitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// errRefreshRejected means Twitch no longer accepts the refresh token: the
// broadcaster disconnected the app or changed their password.
var errRefreshRejected = errors.New("twitch rejected the refresh token")

// twitchClient speaks HTTP to Helix and Twitch's token endpoint.
type twitchClient struct {
	clientID     string
	clientSecret string
	helixURL     string
	tokenURL     string
	http         *http.Client
	now          func() time.Time
}

// helixError is a non-2xx Helix response. message is Twitch's own text, made
// safe to show (safeMessage).
type helixError struct {
	status     int
	message    string
	retryAfter time.Duration
}

func (e *helixError) Error() string {
	return fmt.Sprintf("helix returned %d: %s", e.status, e.message)
}

// mentionsScope reports a 401 about a missing scope, not a bad token. Twitch
// words it several ways, all naming the scope.
func (e *helixError) mentionsScope() bool {
	return strings.Contains(strings.ToLower(e.message), "scope")
}

func isTokenRejected(err error) bool {
	var he *helixError
	return errors.As(err, &he) && he.status == http.StatusUnauthorized && !he.mentionsScope()
}

// translate turns a Helix failure into the *Error the overlay sees.
func translate(err error, scope string) error {
	if err == nil {
		return nil
	}
	var known *Error
	if errors.As(err, &known) {
		return err
	}
	var he *helixError
	if !errors.As(err, &he) {
		return unavailable(err)
	}
	out := &Error{Message: he.message, cause: he}
	switch he.status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		out.Code = CodeRejected
	case http.StatusUnauthorized: // only a scope error gets here (withToken)
		return missingScope(scope)
	case http.StatusForbidden:
		out.Code = CodeForbidden
	case http.StatusNotFound:
		out.Code = CodeNotFound
	case http.StatusConflict:
		out.Code = CodeConflict
	case http.StatusTooManyRequests:
		out.Code = CodeRateLimited
		out.RetryAfter = he.retryAfter
	default:
		return unavailable(he)
	}
	return out
}

// do calls Helix as sess and decodes a 2xx body into out (nil = ignored).
func (c *twitchClient) do(ctx context.Context, sess session, method, path string, query url.Values, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode helix %s: %w", path, err)
		}
		reader = bytes.NewReader(raw)
	}
	target := c.helixURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return fmt.Errorf("build helix %s: %w", path, err)
	}
	req.Header.Set("Client-Id", c.clientID)
	req.Header.Set("Authorization", "Bearer "+sess.accessToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("helix %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read helix %s: %w", path, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var parsed struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &parsed)
		return &helixError{
			status:     resp.StatusCode,
			message:    safeMessage(parsed.Message, sess.accessToken),
			retryAfter: c.retryAfter(resp.Header),
		}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode helix %s: %w", path, err)
	}
	return nil
}

// retryAfter reads Twitch's rate-limit headers. It is 0 unless the token's
// request bucket is empty: endpoint limits (a shoutout cooldown, say) also
// answer 429 but do not say when they end.
func (c *twitchClient) retryAfter(h http.Header) time.Duration {
	if h.Get("Ratelimit-Remaining") != "0" {
		return 0
	}
	reset, err := strconv.ParseInt(h.Get("Ratelimit-Reset"), 10, 64)
	if err != nil {
		return 0
	}
	return min(max(time.Unix(reset, 0).Sub(c.now()), time.Second), 10*time.Minute)
}

// safeMessage bounds Twitch's error text, flattens control characters, and
// drops the token should Twitch ever echo it.
func safeMessage(msg, token string) string {
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	msg = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, msg)), " ")
	if msg == "" {
		return "Twitch refused the request"
	}
	if r := []rune(msg); len(r) > maxErrorMessage {
		msg = string(r[:maxErrorMessage])
	}
	return msg
}

type tokenResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"`
	Scope        []string `json:"scope"`
}

// refresh exchanges a refresh token. errRefreshRejected means it is dead; any
// other error may pass. Errors never carry the response body, which could
// hold credentials.
func (c *twitchClient) refresh(ctx context.Context, refreshToken string) (tokenResponse, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("build token refresh: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("token refresh: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("read token refresh: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		var parsed struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &parsed)
		// Twitch documents 401 but answers 400 "Invalid refresh token". Other
		// 400s mean core-api is misconfigured, which signing in cannot fix.
		if resp.StatusCode == http.StatusUnauthorized ||
			(resp.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(parsed.Message), "refresh token")) {
			return tokenResponse{}, errRefreshRejected
		}
		return tokenResponse{}, fmt.Errorf("token refresh returned %d", resp.StatusCode)
	}
	var tok tokenResponse
	if err := json.Unmarshal(raw, &tok); err != nil {
		return tokenResponse{}, errors.New("token refresh returned an unreadable body")
	}
	if tok.AccessToken == "" {
		return tokenResponse{}, errors.New("token refresh returned no access token")
	}
	return tok, nil
}
