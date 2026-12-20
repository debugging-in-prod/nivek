package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchext"
)

var extGoalSecret = []byte("this-is-a-thirty-two-byte-secret")

func signExtIdentity(t *testing.T, secret []byte, channelID string, exp time.Time) string {
	t.Helper()
	claims := twitchext.IdentityClaims{
		ChannelID:    channelID,
		OpaqueUserID: "A-anon-viewer",
		Role:         "viewer",
		RegisteredClaims: jwtlib.RegisteredClaims{
			ExpiresAt: jwtlib.NewNumericDate(exp),
		},
	}
	tok, err := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		t.Fatalf("sign identity: %v", err)
	}
	return tok
}

// fakeGoalStatus is a goalStatuser keyed by channel; it records the channels
// it was asked about.
type fakeGoalStatus struct {
	mu       sync.Mutex
	byChan   map[string]bitsgoals.StatusResponse
	err      error
	channels []string
}

func (f *fakeGoalStatus) Status(_ context.Context, ch string, _ time.Time) (bitsgoals.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channels = append(f.channels, ch)
	if f.err != nil {
		return bitsgoals.StatusResponse{Top: []bitsgoals.Contributor{}}, f.err
	}
	if st, ok := f.byChan[ch]; ok {
		return st, nil
	}
	return bitsgoals.StatusResponse{Top: []bitsgoals.Contributor{}}, nil
}

func (f *fakeGoalStatus) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.channels...)
}

type extGoalHarness struct {
	goals *fakeGoalStatus
	clock *time.Time
	h     echo.HandlerFunc
}

func newExtGoalHarness(secretFn func() ([]byte, error), goals *fakeGoalStatus) *extGoalHarness {
	clock := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	hs := &extGoalHarness{goals: goals, clock: &clock}
	now := func() time.Time { return *hs.clock }
	if secretFn == nil {
		secretFn = func() ([]byte, error) { return extGoalSecret, nil }
	}
	hs.h = extensionGoalHandler(secretFn, goals, newExtensionGoalCache(now), now, quietLogger())
	return hs
}

func (hs *extGoalHarness) do(t *testing.T, authHeader, rawQuery string) (int, string) {
	t.Helper()
	target := "/api/overlay/extension/goal"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if authHeader != "" {
		req.Header.Set(echo.HeaderAuthorization, authHeader)
	}
	rec := httptest.NewRecorder()
	if err := hs.h(echo.New().NewContext(req, rec)); err != nil {
		t.Fatalf("handler: %v", err)
	}
	return rec.Code, rec.Body.String()
}

func decodeExtGoal(t *testing.T, body string) extensionGoalResponse {
	t.Helper()
	var out extensionGoalResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return out
}

func TestExtensionGoalAuthRejected(t *testing.T) {
	t.Parallel()
	future := time.Now().Add(time.Hour)
	cases := []struct {
		name   string
		header func(t *testing.T) string
		want   int
	}{
		{"no header", func(*testing.T) string { return "" }, http.StatusUnauthorized},
		{"not a bearer", func(t *testing.T) string { return "Basic " + signExtIdentity(t, extGoalSecret, "111", future) }, http.StatusUnauthorized},
		{"wrong secret", func(t *testing.T) string {
			return "Bearer " + signExtIdentity(t, []byte("another-thirty-two-byte-secret!!"), "111", future)
		}, http.StatusForbidden},
		{"expired", func(t *testing.T) string {
			return "Bearer " + signExtIdentity(t, extGoalSecret, "111", time.Now().Add(-time.Hour))
		}, http.StatusForbidden},
		{"no channel_id", func(t *testing.T) string { return "Bearer " + signExtIdentity(t, extGoalSecret, "", future) }, http.StatusForbidden},
		{"garbage", func(*testing.T) string { return "Bearer not.a.jwt" }, http.StatusForbidden},
		{"alg none", func(t *testing.T) string {
			tok, err := jwtlib.NewWithClaims(jwtlib.SigningMethodNone, twitchext.IdentityClaims{
				ChannelID:        "111",
				RegisteredClaims: jwtlib.RegisteredClaims{ExpiresAt: jwtlib.NewNumericDate(future)},
			}).SignedString(jwtlib.UnsafeAllowNoneSignatureType)
			if err != nil {
				t.Fatal(err)
			}
			return "Bearer " + tok
		}, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			goals := &fakeGoalStatus{}
			hs := newExtGoalHarness(nil, goals)
			code, body := hs.do(t, c.header(t), "")
			if code != c.want {
				t.Fatalf("status = %d (%s), want %d", code, body, c.want)
			}
			if len(goals.calls()) != 0 {
				t.Fatalf("goal looked up without a valid token: %v", goals.calls())
			}
		})
	}
}

func TestExtensionGoalDisabledOrMisconfigured(t *testing.T) {
	t.Parallel()
	tok := "Bearer " + signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour))

	hs := newExtGoalHarness(func() ([]byte, error) { return nil, errExtensionDisabled }, &fakeGoalStatus{})
	if code, _ := hs.do(t, tok, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("disabled: status = %d, want 503", code)
	}

	hs = newExtGoalHarness(func() ([]byte, error) { return nil, errors.New("bad base64: detail") }, &fakeGoalStatus{})
	code, body := hs.do(t, tok, "")
	if code != http.StatusInternalServerError || strings.Contains(body, "detail") {
		t.Fatalf("bad secret: status = %d body = %s", code, body)
	}
}

func TestExtensionGoalNoActiveGoal(t *testing.T) {
	t.Parallel()
	hs := newExtGoalHarness(nil, &fakeGoalStatus{})
	code, body := hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)), "")
	if code != http.StatusOK {
		t.Fatalf("status = %d (%s)", code, body)
	}
	if strings.TrimSpace(body) != `{"goal":null,"top":[]}` {
		t.Fatalf("body = %s, want an explicit null goal and empty top", body)
	}
}

func TestExtensionGoalActiveWithTopContributors(t *testing.T) {
	t.Parallel()
	goals := &fakeGoalStatus{byChan: map[string]bitsgoals.StatusResponse{
		"111": {
			Goal: &bitsgoals.Goal{ID: 7, ChannelTwitchID: "111", Title: "Chaos Mode", Target: 500, Current: 250,
				EffectKey: "chaos", Status: bitsgoals.StatusActive},
			Top: []bitsgoals.Contributor{
				{ChatterTwitchID: "9001", ChatterLogin: "alice", Bits: 120},
				{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 90, Anonymous: true},
				{ChatterTwitchID: "9002", ChatterLogin: "bob", Bits: 40},
			},
		},
	}}
	hs := newExtGoalHarness(nil, goals)
	code, body := hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)), "")
	if code != http.StatusOK {
		t.Fatalf("status = %d (%s)", code, body)
	}
	out := decodeExtGoal(t, body)
	if out.Goal == nil || out.Goal.Title != "Chaos Mode" || out.Goal.Current != 250 || out.Goal.Target != 500 ||
		out.Goal.Status != bitsgoals.StatusActive || out.Goal.UnlockedAt != nil {
		t.Fatalf("goal = %+v", out.Goal)
	}
	want := []extensionContributor{{"alice", 120, false}, {"Anonymous", 90, true}, {"bob", 40, false}}
	if fmt.Sprint(out.Top) != fmt.Sprint(want) {
		t.Fatalf("top = %+v, want %+v", out.Top, want)
	}
	// Viewer-facing: no internal ids, channel id or effect key.
	for _, leak := range []string{"9001", "9002", "chatter_twitch_id", "channel_twitch_id", "effect_key", "chaos\"", `"id"`} {
		if strings.Contains(body, leak) {
			t.Fatalf("body leaks %q: %s", leak, body)
		}
	}
}

func TestExtensionGoalUnlocked(t *testing.T) {
	t.Parallel()
	unlockedAt := time.Date(2026, 12, 19, 11, 55, 0, 0, time.UTC)
	goals := &fakeGoalStatus{byChan: map[string]bitsgoals.StatusResponse{
		"111": {
			Goal: &bitsgoals.Goal{ID: 7, ChannelTwitchID: "111", Title: "Chaos Mode", Target: 500, Current: 550,
				Status: bitsgoals.StatusUnlocked, UnlockedAt: &unlockedAt},
			Top: []bitsgoals.Contributor{},
		},
	}}
	hs := newExtGoalHarness(nil, goals)
	code, body := hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)), "")
	if code != http.StatusOK {
		t.Fatalf("status = %d (%s)", code, body)
	}
	out := decodeExtGoal(t, body)
	if out.Goal == nil || out.Goal.Status != bitsgoals.StatusUnlocked || out.Goal.Current != 550 ||
		out.Goal.UnlockedAt == nil || !out.Goal.UnlockedAt.Equal(unlockedAt) {
		t.Fatalf("goal = %+v", out.Goal)
	}
	if out.Top == nil || len(out.Top) != 0 {
		t.Fatalf("top = %#v, want empty list", out.Top)
	}
}

// The channel is the token's channel_id; a channel named in the query string
// (or anywhere else in the request) is ignored.
func TestExtensionGoalChannelFromTokenOnly(t *testing.T) {
	t.Parallel()
	goals := &fakeGoalStatus{byChan: map[string]bitsgoals.StatusResponse{
		"222": {Goal: &bitsgoals.Goal{Title: "Other channel", Target: 1, Status: bitsgoals.StatusActive}},
	}}
	hs := newExtGoalHarness(nil, goals)
	code, body := hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)),
		"channel_id=222&broadcaster_id=222")
	if code != http.StatusOK || strings.Contains(body, "Other channel") {
		t.Fatalf("status = %d body = %s", code, body)
	}
	if got := goals.calls(); fmt.Sprint(got) != "[111]" {
		t.Fatalf("looked up %v, want only the token's channel 111", got)
	}
}

func TestExtensionGoalStatusError(t *testing.T) {
	t.Parallel()
	hs := newExtGoalHarness(nil, &fakeGoalStatus{err: errors.New("db down: secret detail")})
	code, body := hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)), "")
	if code != http.StatusInternalServerError || strings.Contains(body, "secret detail") {
		t.Fatalf("status = %d body = %s", code, body)
	}

	// A channel id the goal store rejects is "no goal", not an error.
	hs = newExtGoalHarness(nil, &fakeGoalStatus{err: fmt.Errorf("channel: %w", bitsgoals.ErrInvalid)})
	code, body = hs.do(t, "Bearer "+signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour)), "")
	if code != http.StatusOK || strings.TrimSpace(body) != `{"goal":null,"top":[]}` {
		t.Fatalf("invalid channel: status = %d body = %s", code, body)
	}
}

// Many viewers of one channel cost one lookup per TTL; another channel is
// looked up on its own; an error is never cached.
func TestExtensionGoalCache(t *testing.T) {
	t.Parallel()
	goals := &fakeGoalStatus{}
	hs := newExtGoalHarness(nil, goals)
	tok111 := "Bearer " + signExtIdentity(t, extGoalSecret, "111", time.Now().Add(time.Hour))
	tok222 := "Bearer " + signExtIdentity(t, extGoalSecret, "222", time.Now().Add(time.Hour))

	for i := 0; i < 5; i++ {
		if code, _ := hs.do(t, tok111, ""); code != http.StatusOK {
			t.Fatalf("status = %d", code)
		}
	}
	hs.do(t, tok222, "")
	if got := goals.calls(); fmt.Sprint(got) != "[111 222]" {
		t.Fatalf("calls = %v, want one per channel", got)
	}
	*hs.clock = hs.clock.Add(extensionGoalCacheTTL)
	hs.do(t, tok111, "")
	if got := goals.calls(); len(got) != 3 {
		t.Fatalf("calls = %v, want a fresh lookup after the TTL", got)
	}

	failing := &fakeGoalStatus{err: errors.New("db down")}
	hs = newExtGoalHarness(nil, failing)
	hs.do(t, tok111, "")
	hs.do(t, tok111, "")
	if got := failing.calls(); len(got) != 2 {
		t.Fatalf("calls = %v, an error must not be cached", got)
	}
}

func TestExtensionGoalCacheBounded(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c := newExtensionGoalCache(func() time.Time { return clock })
	for i := 0; i < extensionGoalCacheMax*2; i++ {
		c.put(fmt.Sprint(i), extensionGoalResponse{})
	}
	if n := len(c.entries); n > extensionGoalCacheMax {
		t.Fatalf("cache grew to %d entries, cap %d", n, extensionGoalCacheMax)
	}
}

// TestExtensionGoalRouteRegistered guards register.go: the panel route is a
// GET outside the session and bot-HMAC middleware (the viewer has neither; the
// handler verifies the Extension token itself), and the mint, revoke and
// settings-sync hooks share one subscription lock instance. Those hooks, the
// webhook and the connect endpoint also share one enabled-types tracker, and
// main.go hands the same lock and tracker to the boot reconcile.
func TestExtensionGoalRouteRegistered(t *testing.T) {
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*e\.GET\(apilib\.GetOverlayExtensionGoal, overlay\.NewGetExtensionGoalEndpoint\([^)]*\)\)\s*$`)
	if !re.Match(src) {
		t.Error("register.go must register GetOverlayExtensionGoal as a plain GET (no authenticated/botAuth middleware)")
	}
	for _, want := range []string{
		`overlay.NewCreateDeviceEndpoint(svc, overlayRelay, overlayRegistry, overlaySubLocks, overlayEnabledSubs)`,
		`overlay.NewRevokeDeviceEndpoint(svc, overlayRelay, overlayRegistry, overlaySubLocks, overlayEnabledSubs)`,
		`overlay.NewChannelPointsSubscriptionSync(svc, overlayRelay, overlaySubLocks, overlayEnabledSubs)`,
		`overlay.NewEventSubEndpoint(svc, overlayRelay, overlayRegistry, overlayIngestLocks, overlayEnabledSubs)`,
		`overlay.NewConnectEndpoint(svc, overlayRelay, overlayRegistry, overlayEnabledSubs)`,
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("register.go must pass the shared subscription lock and tracker: %s", want)
		}
	}
	if strings.Contains(string(src), "NewSubscriptionLocks()") || strings.Contains(string(src), "NewEnabledSubscriptions()") {
		t.Error("register.go must use the lock and tracker main.go passes in, not build its own")
	}

	mainSrc, err := os.ReadFile("../../main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`routes.RegisterRoutes(svc, api, overlaySubLocks, overlayEnabledSubs)`,
		`overlaySubLocks, overlayEnabledSubs, svc.Logger())`,
	} {
		if !strings.Contains(string(mainSrc), want) {
			t.Errorf("main.go must share the lock and tracker with the boot reconcile: %s", want)
		}
	}
}
