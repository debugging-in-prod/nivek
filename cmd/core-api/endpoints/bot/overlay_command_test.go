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
	"time"

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const overlayCommandBody = `{"channel_twitch_id":"9","command":"b","args":["20"],"user_id":"42","user_login":"alice","user_name":"Alice","user_color":"#FF7F50","is_mod":true,"is_broadcaster":false}`

func overlayCommandNow() time.Time { return spinAt }

func TestOverlayCommandEndpoint(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	h := postOverlayCommandHandler(registry, overlayCommandNow)

	rec := serve(h, http.MethodPost, "/", overlayCommandBody)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"delivered":false}` {
		t.Fatalf("no overlay connected: %d %s", rec.Code, rec.Body)
	}

	conn := registry.AddBroadcaster(7, 1, "9", func() {})
	rec = serve(h, http.MethodPost, "/", overlayCommandBody)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"delivered":true}` {
		t.Fatalf("overlay connected: %d %s", rec.Code, rec.Body)
	}
	if len(conn.Out()) != 1 {
		t.Fatalf("queued %d frames, want only the one sent while connected", len(conn.Out()))
	}
	want := overlayrelay.ServerFrame{Type: overlayrelay.MsgCommand, CommandPayload: &overlayrelay.CommandPayload{
		Command: "b", Args: []string{"20"}, UserID: "42", UserLogin: "alice", UserName: "Alice",
		UserColor: "#FF7F50", IsMod: true, TS: "2026-12-05T12:00:00Z",
	}}
	if got := <-conn.Out(); !reflect.DeepEqual(got, want) {
		t.Fatalf("frame = %+v %+v", got, got.CommandPayload)
	}

	for name, body := range map[string]string{
		"not json":   `{`,
		"empty":      `{}`,
		"plain chat": strings.Replace(overlayCommandBody, `"command":"b"`, `"command":"hello chat"`, 1),
	} {
		if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if len(conn.Out()) != 0 {
		t.Error("an invalid request reached the overlay")
	}
}

// TestOverlayCommandRequiresBotHMAC drives the real client and raw requests
// through the middleware register.go uses. Not parallel: it sets an env var.
func TestOverlayCommandRequiresBotHMAC(t *testing.T) {
	const envKey = "OVERLAY_COMMAND_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	const wrongKeyHex = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	t.Setenv(envKey, keyHex)

	registry := overlayrelay.NewRegistry()
	conn := registry.AddBroadcaster(7, 1, "9", func() {})
	e := echo.New()
	e.Group("/api").POST(apilib.PostBotOverlayCommand, postOverlayCommandHandler(registry, overlayCommandNow), nivekmiddleware.NewHMACMiddleware(envKey))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	req := overlayrelay.CommandRequest{ChannelTwitchID: "9", Command: "nuke", UserID: "42", UserLogin: "alice"}
	push := func(key string) (overlayrelay.CommandResponse, error) {
		client, err := apilib.NewCoreAPIClient(srv.URL, key)
		if err != nil {
			t.Fatal(err)
		}
		return client.PushOverlayCommand(context.Background(), req)
	}

	if _, err := push(wrongKeyHex); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("wrong key: err = %v, want 401", err)
	}
	resp, err := http.Post(srv.URL+"/api"+apilib.PostBotOverlayCommand, "application/json", strings.NewReader(overlayCommandBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		t.Fatalf("unsigned: status %d, want refused", resp.StatusCode)
	}
	if len(conn.Out()) != 0 {
		t.Fatal("an unauthenticated request reached the overlay")
	}

	res, err := push(keyHex)
	if err != nil || !res.Delivered || len(conn.Out()) != 1 {
		t.Fatalf("signed: %+v, %v, queued %d", res, err, len(conn.Out()))
	}
}

func TestOverlayCommandRouteRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*e\.POST\(apilib\.PostBotOverlayCommand,.*, botAuth\)\s*$`).Match(src) {
		t.Fatal("register.go must register apilib.PostBotOverlayCommand with botAuth")
	}
}
