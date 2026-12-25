package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const overlayActivityBody = `{"channel_twitch_id":"9","level":0.4,"msgs_per_min":8,"target":20,"triggered":false,"cooldown":true,"live":true}`

func TestOverlayActivityEndpoint(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	h := postOverlayActivityHandler(registry, overlayCommandNow)

	rec := serve(h, http.MethodPost, "/", overlayActivityBody)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"delivered":false}` {
		t.Fatalf("no overlay connected: %d %s", rec.Code, rec.Body)
	}

	conn := registry.AddBroadcaster(7, 1, "9", func() {})
	other := registry.AddBroadcaster(8, 2, "10", func() {})
	rec = serve(h, http.MethodPost, "/", overlayActivityBody)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"delivered":true}` {
		t.Fatalf("overlay connected: %d %s", rec.Code, rec.Body)
	}
	if len(conn.Out()) != 1 || len(other.Out()) != 0 {
		t.Fatalf("queued %d and %d frames, want only the channel's own, sent while connected", len(conn.Out()), len(other.Out()))
	}
	want := overlayrelay.ServerFrame{Type: overlayrelay.MsgChatActivity, ActivityPayload: &overlayrelay.ActivityPayload{
		Level: 0.4, MsgsPerMin: 8, Target: 20, Cooldown: true, Live: true,
	}, TS: "2026-12-05T12:00:00Z"}
	if got := <-conn.Out(); !reflect.DeepEqual(got, want) {
		t.Fatalf("frame = %+v %+v", got, got.ActivityPayload)
	}

	for name, body := range map[string]string{
		"not json":     `{`,
		"empty":        `{}`,
		"wrong type":   strings.Replace(overlayActivityBody, `"level":0.4`, `"level":"0.4"`, 1),
		"out of range": strings.Replace(overlayActivityBody, `"level":0.4`, `"level":1.4`, 1),
		"offline busy": strings.Replace(overlayActivityBody, `"live":true`, `"live":false`, 1),
	} {
		if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if len(conn.Out()) != 0 {
		t.Error("an invalid request reached the overlay")
	}
}

// Drives the real client and a raw request through the middleware register.go
// uses. Not parallel: it sets an env var.
func TestOverlayActivityRequiresBotHMAC(t *testing.T) {
	const envKey = "OVERLAY_ACTIVITY_TEST_BOT_API_HMAC_KEY"
	keyHex, wrongKeyHex := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	t.Setenv(envKey, keyHex)

	registry := overlayrelay.NewRegistry()
	conn := registry.AddBroadcaster(7, 1, "9", func() {})
	e := echo.New()
	e.Group("/api").POST(apilib.PostBotOverlayActivity, postOverlayActivityHandler(registry, overlayCommandNow), nivekmiddleware.NewHMACMiddleware(envKey))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	push := func(key string) (overlayrelay.ActivityResponse, error) {
		client, err := apilib.NewCoreAPIClient(srv.URL, key)
		if err != nil {
			t.Fatal(err)
		}
		return client.PushOverlayActivity(context.Background(), overlayrelay.ActivityRequest{
			ChannelTwitchID: "9",
			ActivityPayload: overlayrelay.ActivityPayload{Level: 1, MsgsPerMin: 21, Target: 20, Triggered: true, Cooldown: true, Live: true},
		})
	}

	if _, err := push(wrongKeyHex); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("wrong key: err = %v, want 401", err)
	}
	resp, err := http.Post(srv.URL+"/api"+apilib.PostBotOverlayActivity, "application/json", strings.NewReader(overlayActivityBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsigned: status %d, want 400 like every bot route", resp.StatusCode)
	}
	if len(conn.Out()) != 0 {
		t.Fatal("an unauthenticated request reached the overlay")
	}

	res, err := push(keyHex)
	if err != nil || !res.Delivered || len(conn.Out()) != 1 {
		t.Fatalf("signed: %+v, %v, queued %d", res, err, len(conn.Out()))
	}
	if got := <-conn.Out(); got.ActivityPayload == nil || !got.Triggered || got.MsgsPerMin != 21 {
		t.Fatalf("frame = %+v", got.ActivityPayload)
	}
}

func TestOverlayActivityRouteRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*e\.POST\(apilib\.PostBotOverlayActivity,.*, botAuth\)\s*$`).Match(src) {
		t.Fatal("register.go must register apilib.PostBotOverlayActivity with botAuth")
	}
}
