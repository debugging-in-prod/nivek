package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaytwitch"
)

const (
	twAccess   = "secret-access"
	twRefresh  = "secret-refresh"
	twRenewed  = "renewed-access"
	twClientID = "cid"
	twSecret   = "client-secret"
	twOwnerID  = "1001"
)

// twStore holds the token of user 3, the owner of fakeDiagAuth's device.
type twStore struct {
	row *overlaytwitch.StoredToken
	err error
}

func (s *twStore) Get(_ context.Context, userID int) (overlaytwitch.StoredToken, bool, error) {
	if s.err != nil || s.row == nil || s.row.UserID != userID {
		return overlaytwitch.StoredToken{}, false, s.err
	}
	return *s.row, true, nil
}
func (s *twStore) Put(_ context.Context, t overlaytwitch.StoredToken) error {
	s.row = &t
	return nil
}
func (s *twStore) Swap(_ context.Context, _ string, t overlaytwitch.StoredToken) (bool, error) {
	s.row = &t
	return true, nil
}

type twCall struct {
	method, path string
	query        map[string][]string
	body         string
	token        string
}

// twFixture is the real routes, handlers and service in front of a mock
// Twitch that answers every Helix call with status and body.
type twFixture struct {
	t      *testing.T
	e      *echo.Echo
	auth   *fakeDiagAuth
	store  *twStore
	logs   *bytes.Buffer
	calls  []twCall
	status int
	body   string
	header map[string]string
	reject string // access token Twitch answers 401 for
}

func newTwFixture(t *testing.T, status int, body string) *twFixture {
	return newTwFixtureWith(t, status, body, time.Hour, overlaytwitch.RequiredScopes())
}

func newTwFixtureWith(t *testing.T, status int, body string, expiresIn time.Duration, scopes []string) *twFixture {
	t.Helper()
	f := &twFixture{t: t, auth: &fakeDiagAuth{}, store: &twStore{}, logs: &bytes.Buffer{}, status: status, body: body}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"access_token":"`+twRenewed+`","refresh_token":"`+twRefresh+`2","expires_in":3600}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.calls = append(f.calls, twCall{r.Method, r.URL.Path, r.URL.Query(), string(raw), token})
		if token == f.reject {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Invalid OAuth token"}`)
			return
		}
		for k, v := range f.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.body)
	}))
	t.Cleanup(srv.Close)

	logger := logrus.New()
	logger.SetOutput(f.logs)
	svc := overlaytwitch.NewServiceWithStore(f.store, logger, overlaytwitch.Config{
		ClientID: twClientID, ClientSecret: twSecret, HelixURL: srv.URL, TokenURL: srv.URL + "/token",
	})
	if err := svc.SaveGrant(context.Background(), 3, overlaytwitch.Grant{
		TwitchUserID: twOwnerID, AccessToken: twAccess, RefreshToken: twRefresh, Scopes: scopes, ExpiresIn: expiresIn,
	}); err != nil {
		t.Fatal(err)
	}

	f.e = echo.New()
	g := f.e.Group("/api")
	g.GET(apilib.GetOverlayTwitchUser, getTwitchUserHandler(f.auth, svc, logger))
	g.GET(apilib.GetOverlayTwitchUserColor, getTwitchUserColorHandler(f.auth, svc, logger))
	g.GET(apilib.GetOverlayTwitchStreams, getTwitchStreamsHandler(f.auth, svc, logger))
	g.POST(apilib.PostOverlayTwitchChat, postTwitchChatHandler(f.auth, svc, logger))
	g.POST(apilib.PostOverlayTwitchAnnouncement, postTwitchAnnouncementHandler(f.auth, svc, logger))
	g.POST(apilib.PostOverlayTwitchShoutout, postTwitchShoutoutHandler(f.auth, svc, logger))
	g.POST(apilib.PostOverlayTwitchRaid, postTwitchRaidHandler(f.auth, svc, logger))
	g.PUT(apilib.PutOverlayTwitchChannel, putTwitchChannelHandler(f.auth, svc, logger))
	g.GET(apilib.GetOverlayTwitchRewards, getTwitchRewardsHandler(f.auth, svc, logger))
	g.PUT(apilib.PutOverlayTwitchReward, putTwitchRewardHandler(f.auth, svc, logger))
	return f
}

// do sends one request and checks that neither the response nor the log ever
// holds a credential.
func (f *twFixture) do(method, path, body, authorization string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, "/api/overlay/twitch"+path, strings.NewReader(body))
	if authorization != "" {
		req.Header.Set(echo.HeaderAuthorization, authorization)
	}
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, req)
	for _, secret := range []string{twAccess, twRefresh, twRenewed, twSecret, testDeviceToken} {
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(f.logs.String(), secret) {
			f.t.Fatalf("%s %s leaked a credential:\n%s\n%s", method, path, rec.Body, f.logs)
		}
	}
	return rec
}

func (f *twFixture) ok(method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(method, path, body, "Bearer "+testDeviceToken)
}

func wantTwError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) twitchErrorBody {
	t.Helper()
	var got twitchErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	if rec.Code != status || got.Code != code || got.Error == "" {
		t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body, status, code)
	}
	return got
}

const rewardJSON = `{"broadcaster_id":"1001","broadcaster_login":"me","broadcaster_name":"Me","id":"r-1","title":"beans","prompt":"p","cost":50,"image":null,"default_image":{"url_1x":"a","url_2x":"b","url_4x":"c"},"background_color":"#00E5CB","is_enabled":true,"is_user_input_required":false,"max_per_stream_setting":{"is_enabled":true,"max_per_stream":5},"max_per_user_per_stream_setting":{"is_enabled":true,"max_per_user_per_stream":2},"global_cooldown_setting":{"is_enabled":true,"global_cooldown_seconds":60},"is_paused":false,"is_in_stock":true,"should_redemptions_skip_request_queue":false,"redemptions_redeemed_current_stream":null,"cooldown_expires_at":null}`

// twRoutes is every route: its request, what Twitch must receive and answers,
// and what the overlay gets.
var twRoutes = []struct {
	name, method, path, body string
	helixMethod, helixPath   string
	helixQuery               map[string][]string
	helixBody                string
	status                   int
	reply, want              string
}{
	{
		name: "user by id", method: "GET", path: "/user?id=42",
		helixMethod: "GET", helixPath: "/users", helixQuery: map[string][]string{"id": {"42"}},
		status: 200, reply: `{"data":[{"id":"42","login":"bob","display_name":"Bob","type":"","broadcaster_type":"affiliate","description":"d","profile_image_url":"p","offline_image_url":"o","view_count":9,"email":"private@example.com","created_at":"2020-01-01T00:00:00Z"}]}`,
		want: `{"id":"42","login":"bob","display_name":"Bob","type":"","broadcaster_type":"affiliate","description":"d","profile_image_url":"p","offline_image_url":"o","created_at":"2020-01-01T00:00:00Z"}`,
	},
	{
		name: "user by typed login", method: "GET", path: "/user?login=%40Bob",
		helixMethod: "GET", helixPath: "/users", helixQuery: map[string][]string{"login": {"bob"}},
		status: 200, reply: `{"data":[{"id":"42","login":"bob"}]}`,
		want: `{"id":"42","login":"bob","display_name":"","type":"","broadcaster_type":"","description":"","profile_image_url":"","offline_image_url":"","created_at":""}`,
	},
	{
		name: "color", method: "GET", path: "/user/color?user_id=42",
		helixMethod: "GET", helixPath: "/chat/color", helixQuery: map[string][]string{"user_id": {"42"}},
		status: 200, reply: `{"data":[{"user_id":"42","user_login":"bob","user_name":"Bob","color":"#9146FF"}]}`,
		want: `{"user_id":"42","user_login":"bob","user_name":"Bob","color":"#9146FF"}`,
	},
	{
		name: "streams", method: "GET", path: "/streams?user_id=42&user_id=43",
		helixMethod: "GET", helixPath: "/streams", helixQuery: map[string][]string{"user_id": {"42", "43"}, "type": {"live"}, "first": {"100"}},
		status: 200, reply: `{"data":[{"id":"9","user_id":"42","user_login":"bob","user_name":"Bob","game_id":"1","game_name":"G","type":"live","title":"T","tags":["x"],"viewer_count":7,"started_at":"2026-12-24T10:00:00Z","language":"en","thumbnail_url":"https://x/{width}x{height}.jpg"}],"pagination":{}}`,
		want: `{"streams":[{"id":"9","user_id":"42","user_login":"bob","user_name":"Bob","game_id":"1","game_name":"G","type":"live","title":"T","viewer_count":7,"started_at":"2026-12-24T10:00:00Z","language":"en","thumbnail_url":"https://x/{width}x{height}.jpg"}]}`,
	},
	{
		name: "nobody live", method: "GET", path: "/streams?user_id=42",
		helixMethod: "GET", helixPath: "/streams", helixQuery: map[string][]string{"user_id": {"42"}, "type": {"live"}, "first": {"100"}},
		status: 200, reply: `{"data":[],"pagination":{}}`, want: `{"streams":[]}`,
	},
	{
		name: "chat in own channel", method: "POST", path: "/chat", body: `{"message":"/me says\nhi"}`,
		helixMethod: "POST", helixPath: "/chat/messages", helixQuery: map[string][]string{},
		helixBody: `{"broadcaster_id":"1001","sender_id":"1001","message":"me says hi"}`,
		status:    200, reply: `{"data":[{"message_id":"m1","is_sent":true,"drop_reason":null}]}`,
		want: `{"message_id":"m1","message":"me says hi"}`,
	},
	{
		name: "chat in another channel", method: "POST", path: "/chat", body: `{"message":"hi","broadcaster_id":"42"}`,
		helixMethod: "POST", helixPath: "/chat/messages", helixQuery: map[string][]string{},
		helixBody: `{"broadcaster_id":"42","sender_id":"1001","message":"hi"}`,
		status:    200, reply: `{"data":[{"message_id":"m2","is_sent":true}]}`,
		want: `{"message_id":"m2","message":"hi"}`,
	},
	{
		name: "announcement", method: "POST", path: "/announcement", body: `{"message":"look","color":"Purple"}`,
		helixMethod: "POST", helixPath: "/chat/announcements", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "moderator_id": {"1001"}},
		helixBody: `{"message":"look","color":"purple"}`,
		status:    204, want: `{"message":"look","color":"purple"}`,
	},
	{
		name: "announcement default color", method: "POST", path: "/announcement", body: `{"message":"look"}`,
		helixMethod: "POST", helixPath: "/chat/announcements", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "moderator_id": {"1001"}},
		helixBody: `{"message":"look","color":"primary"}`,
		status:    204, want: `{"message":"look","color":"primary"}`,
	},
	{
		name: "shoutout", method: "POST", path: "/shoutout", body: `{"to_broadcaster_id":"42"}`,
		helixMethod: "POST", helixPath: "/chat/shoutouts", helixQuery: map[string][]string{"from_broadcaster_id": {"1001"}, "to_broadcaster_id": {"42"}, "moderator_id": {"1001"}},
		status: 204, want: `{"to_broadcaster_id":"42"}`,
	},
	{
		name: "raid", method: "POST", path: "/raid", body: `{"to_broadcaster_id":"42"}`,
		helixMethod: "POST", helixPath: "/raids", helixQuery: map[string][]string{"from_broadcaster_id": {"1001"}, "to_broadcaster_id": {"42"}},
		status: 200, reply: `{"data":[{"created_at":"2026-12-24T12:00:00Z","is_mature":false}]}`,
		want: `{"to_broadcaster_id":"42","created_at":"2026-12-24T12:00:00Z"}`,
	},
	{
		name: "title", method: "PUT", path: "/channel", body: `{"title":" New title "}`,
		helixMethod: "PATCH", helixPath: "/channels", helixQuery: map[string][]string{"broadcaster_id": {"1001"}},
		helixBody: `{"title":"New title"}`,
		status:    204, want: `{"title":"New title"}`,
	},
	{
		name: "rewards", method: "GET", path: "/rewards",
		helixMethod: "GET", helixPath: "/channel_points/custom_rewards", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "only_manageable_rewards": {"false"}},
		status: 200, reply: `{"data":[` + rewardJSON + `]}`, want: `{"rewards":[` + rewardJSON + `]}`,
	},
	{
		name: "manageable rewards, none", method: "GET", path: "/rewards?only_manageable=true",
		helixMethod: "GET", helixPath: "/channel_points/custom_rewards", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "only_manageable_rewards": {"true"}},
		status: 200, reply: `{"data":[]}`, want: `{"rewards":[]}`,
	},
	{
		name: "disable reward", method: "PUT", path: "/rewards/r-1", body: `{"is_enabled":false}`,
		helixMethod: "PATCH", helixPath: "/channel_points/custom_rewards", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "id": {"r-1"}},
		helixBody: `{"is_enabled":false}`,
		status:    200, reply: `{"data":[` + rewardJSON + `]}`, want: rewardJSON,
	},
	{
		name: "reward title and state", method: "PUT", path: "/rewards/r-1", body: `{"is_enabled":true,"title":"beans"}`,
		helixMethod: "PATCH", helixPath: "/channel_points/custom_rewards", helixQuery: map[string][]string{"broadcaster_id": {"1001"}, "id": {"r-1"}},
		helixBody: `{"is_enabled":true,"title":"beans"}`,
		status:    200, reply: `{"data":[` + rewardJSON + `]}`, want: rewardJSON,
	},
}

func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	if got == "" || want == "" {
		return got == want
	}
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("not JSON: %q", got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("not JSON: %q", want)
	}
	return reflect.DeepEqual(g, w)
}

func TestTwitchRoutes(t *testing.T) {
	for _, tc := range twRoutes {
		t.Run(tc.name, func(t *testing.T) {
			f := newTwFixture(t, tc.status, tc.reply)
			rec := f.ok(tc.method, tc.path, tc.body)
			if rec.Code != 200 || !sameJSON(t, rec.Body.String(), tc.want) {
				t.Fatalf("got %d %s\nwant 200 %s", rec.Code, rec.Body, tc.want)
			}
			if len(f.calls) != 1 {
				t.Fatalf("%d Twitch calls, want 1", len(f.calls))
			}
			c := f.calls[0]
			if c.method != tc.helixMethod || c.path != tc.helixPath || c.token != twAccess {
				t.Errorf("Twitch got %s %s", c.method, c.path)
			}
			if !reflect.DeepEqual(c.query, tc.helixQuery) {
				t.Errorf("Twitch query %v, want %v", c.query, tc.helixQuery)
			}
			if !sameJSON(t, c.body, tc.helixBody) {
				t.Errorf("Twitch body %s, want %s", c.body, tc.helixBody)
			}
		})
	}
}

// Every route refuses a bad device token before Twitch or the stored token is
// touched, answers 403 for a broadcaster without a stored token, and renews an
// expired or rejected token by itself.
func TestTwitchRoutesAuthAndRefresh(t *testing.T) {
	revoked := "Bearer rsov_" + strings.Repeat("B", 43)
	for _, tc := range twRoutes {
		t.Run(tc.name, func(t *testing.T) {
			f := newTwFixture(t, tc.status, tc.reply)
			for name, header := range map[string]string{
				"missing": "", "revoked or unknown": revoked, "not a device token": "Bearer nope",
				"empty": "Bearer ", "wrong scheme": "Basic " + testDeviceToken,
			} {
				rec := f.do(tc.method, tc.path, tc.body, header)
				wantTwError(t, rec, 401, "invalid_device_token")
				if rec.Header().Get(echo.HeaderWWWAuthenticate) != "Bearer" {
					t.Errorf("%s: no WWW-Authenticate", name)
				}
			}
			f.auth.err = errors.New("db down")
			wantTwError(t, f.ok(tc.method, tc.path, tc.body), 500, "internal_error")
			f.auth.err = nil

			row := f.store.row
			f.store.row = nil
			wantTwError(t, f.ok(tc.method, tc.path, tc.body), 403, "twitch_reauth_required")
			f.store.row, f.store.err = row, errors.New("relation does not exist")
			wantTwError(t, f.ok(tc.method, tc.path, tc.body), 500, "internal_error")
			if len(f.calls) != 0 {
				t.Fatalf("refused requests reached Twitch: %+v", f.calls)
			}

			expired := newTwFixtureWith(t, tc.status, tc.reply, -time.Hour, overlaytwitch.RequiredScopes())
			if rec := expired.ok(tc.method, tc.path, tc.body); rec.Code != 200 || !sameJSON(t, rec.Body.String(), tc.want) {
				t.Fatalf("expired token: %d %s", rec.Code, rec.Body)
			}
			if len(expired.calls) != 1 || expired.calls[0].token != twRenewed {
				t.Fatal("expired token was not renewed before the call")
			}

			rejected := newTwFixture(t, tc.status, tc.reply)
			rejected.reject = twAccess
			if rec := rejected.ok(tc.method, tc.path, tc.body); rec.Code != 200 || !sameJSON(t, rec.Body.String(), tc.want) {
				t.Fatalf("rejected token: %d %s", rec.Code, rec.Body)
			}
			if len(rejected.calls) != 2 || rejected.calls[1].token != twRenewed || rejected.calls[1].body != rejected.calls[0].body {
				t.Fatalf("rejected token: calls %+v", rejected.calls)
			}
		})
	}
}

func TestTwitchMissingScope(t *testing.T) {
	want := map[string]string{
		"/chat": "user:write:chat", "/announcement": "moderator:manage:announcements",
		"/shoutout": "moderator:manage:shoutouts", "/raid": "channel:manage:raids",
		"/channel": "channel:manage:broadcast", "/rewards": "channel:read:redemptions",
		"/rewards/r-1": "channel:manage:redemptions",
	}
	for _, tc := range twRoutes {
		path, _, _ := strings.Cut(tc.path, "?")
		f := newTwFixtureWith(t, tc.status, tc.reply, time.Hour, nil)
		rec := f.ok(tc.method, tc.path, tc.body)
		scope, scoped := want[path]
		if !scoped {
			if rec.Code != 200 {
				t.Errorf("%s needs no scope but got %d %s", tc.name, rec.Code, rec.Body)
			}
			continue
		}
		if got := wantTwError(t, rec, 403, "missing_twitch_scope"); got.RequiredScope != scope {
			t.Errorf("%s: required_scope = %q, want %q", tc.name, got.RequiredScope, scope)
		}
	}
}

func TestTwitchInvalidRequests(t *testing.T) {
	cases := []struct{ name, method, path, body string }{
		{"user without id or login", "GET", "/user", ""},
		{"user with both", "GET", "/user?id=1&login=a", ""},
		{"user id not numeric", "GET", "/user?id=abc", ""},
		{"bad login", "GET", "/user?login=a%20b", ""},
		{"color without id", "GET", "/user/color", ""},
		{"no stream ids", "GET", "/streams", ""},
		{"bad stream id", "GET", "/streams?user_id=1&user_id=x", ""},
		{"comma list", "GET", "/streams?user_id=1,2", ""},
		{"too many stream ids", "GET", "/streams?user_id=1" + strings.Repeat("&user_id=1", 100), ""},
		{"empty body", "POST", "/chat", ""},
		{"not json", "POST", "/chat", "hi"},
		{"unknown field", "POST", "/chat", `{"message":"hi","text":"x"}`},
		{"trailing data", "POST", "/chat", `{"message":"hi"}{}`},
		{"only a slash", "POST", "/chat", `{"message":" / "}`},
		{"bad chat target", "POST", "/chat", `{"message":"hi","broadcaster_id":"bob"}`},
		{"numeric chat target", "POST", "/chat", `{"message":"hi","broadcaster_id":42}`},
		{"oversized body", "POST", "/chat", `{"message":"` + strings.Repeat("a", maxTwitchBody) + `"}`},
		{"empty announcement", "POST", "/announcement", `{"message":""}`},
		{"bad color", "POST", "/announcement", `{"message":"hi","color":"red"}`},
		{"no shoutout target", "POST", "/shoutout", `{}`},
		{"no raid target", "POST", "/raid", `{}`},
		{"blank title", "PUT", "/channel", `{"title":"  "}`},
		{"long title", "PUT", "/channel", `{"title":"` + strings.Repeat("a", 141) + `"}`},
		{"bad only_manageable", "GET", "/rewards?only_manageable=1", ""},
		{"empty reward update", "PUT", "/rewards/r-1", `{}`},
		{"blank reward title", "PUT", "/rewards/r-1", `{"title":""}`},
		{"long reward title", "PUT", "/rewards/r-1", `{"title":"` + strings.Repeat("a", 46) + `"}`},
		{"bad reward id", "PUT", "/rewards/a%26b", `{"is_enabled":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTwFixture(t, 200, `{"data":[]}`)
			wantTwError(t, f.ok(tc.method, tc.path, tc.body), 400, "invalid_request")
			if len(f.calls) != 0 {
				t.Fatal("invalid request reached Twitch")
			}
		})
	}
}

func TestTwitchFailures(t *testing.T) {
	raid := `{"to_broadcaster_id":"42"}`
	cases := []struct {
		name, method, path, body string
		status                   int
		reply                    string
		wantStatus               int
		wantCode, wantError      string
	}{
		{"unknown user", "GET", "/user?id=42", "", 200, `{"data":[]}`, 404, "user_not_found", ""},
		{"unknown color user", "GET", "/user/color?user_id=42", "", 200, `{"data":[]}`, 404, "user_not_found", ""},
		{"dropped message", "POST", "/chat", `{"message":"hi"}`, 200, `{"data":[{"message_id":"","is_sent":false,"drop_reason":{"code":"msg_duplicate","message":"Your message is identical."}}]}`, 422, "message_dropped", "Your message is identical."},
		{"not live shoutout", "POST", "/shoutout", raid, 400, `{"message":"The broadcaster is not streaming live."}`, 400, "twitch_rejected", "The broadcaster is not streaming live."},
		{"already raiding", "POST", "/raid", raid, 409, `{"message":"already raiding"}`, 409, "twitch_conflict", "already raiding"},
		{"raid target gone", "POST", "/raid", raid, 404, `{"message":"not found"}`, 404, "twitch_not_found", "not found"},
		{"banned in chat", "POST", "/chat", `{"message":"hi","broadcaster_id":"42"}`, 403, `{"message":"not permitted"}`, 403, "twitch_forbidden", "not permitted"},
		{"reward of another app", "PUT", "/rewards/r-1", `{"is_enabled":true}`, 403, `{"message":"The ID in the Client-Id header must match the client ID used to create the custom reward."}`, 403, "reward_not_manageable", ""},
		{"update, not an affiliate", "PUT", "/rewards/r-1", `{"is_enabled":true}`, 403, `{"message":"The broadcaster is not a partner or affiliate."}`, 403, "twitch_forbidden", ""},
		{"list, not an affiliate", "GET", "/rewards", "", 403, `{"message":"The broadcaster is not a partner or affiliate."}`, 403, "twitch_forbidden", ""},
		{"rate limited", "GET", "/user?id=42", "", 429, `{"message":"slow down"}`, 429, "twitch_rate_limited", "slow down"},
		{"twitch down", "GET", "/user?id=42", "", 500, `<html>`, 502, "twitch_unavailable", ""},
		{"garbage reply", "GET", "/user?id=42", "", 200, `<html>`, 502, "twitch_unavailable", ""},
		{"empty chat reply", "POST", "/chat", `{"message":"hi"}`, 200, `{"data":[]}`, 502, "twitch_unavailable", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTwFixture(t, tc.status, tc.reply)
			f.header = map[string]string{"Ratelimit-Remaining": "0", "Ratelimit-Reset": "1"}
			rec := f.ok(tc.method, tc.path, tc.body)
			got := wantTwError(t, rec, tc.wantStatus, tc.wantCode)
			if tc.wantError != "" && got.Error != tc.wantError {
				t.Errorf("error = %q, want %q", got.Error, tc.wantError)
			}
			if hasRetry := rec.Header().Get(echo.HeaderRetryAfter) != ""; hasRetry != (tc.wantStatus == 429) {
				t.Errorf("Retry-After = %q", rec.Header().Get(echo.HeaderRetryAfter))
			}
			if len(f.calls) != 1 {
				t.Errorf("%d Twitch calls, want 1", len(f.calls))
			}
		})
	}
}

// The routes authenticate in the handler, so register.go must bind each one
// without the session or bot middleware (which would refuse the overlay).
func TestTwitchRoutesRegistered(t *testing.T) {
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*e\.(GET|POST|PUT)\(apilib\.(\w*OverlayTwitch\w*), overlay\.New\w+Endpoint\(svc, overlayRelay, overlayTwitch\)\)$`)
	if got := len(re.FindAll(src, -1)); got != 10 {
		t.Errorf("%d overlay Twitch routes registered without middleware, want 10", got)
	}
	if n := strings.Count(string(src), "overlaytwitch.NewService("); n != 1 {
		t.Errorf("overlaytwitch.NewService built %d times, want one shared instance", n)
	}
}
