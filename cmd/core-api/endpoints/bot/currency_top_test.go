package bot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

type fakeLeaderboard struct {
	res      slots.LeaderboardResult
	err      error
	channels []string
}

func (f *fakeLeaderboard) Leaderboard(_ context.Context, channelTwitchID string) (slots.LeaderboardResult, error) {
	f.channels = append(f.channels, channelTwitchID)
	return f.res, f.err
}

func TestCurrencyTopHandler(t *testing.T) {
	t.Parallel()
	svc := &fakeLeaderboard{res: slots.LeaderboardResult{
		Entries:  []slots.LeaderboardEntry{{ChatterLogin: "alice", Balance: 540}, {ChatterLogin: "bob", Balance: 300}},
		UnitName: "coins",
	}}
	h := getCurrencyTopHandler(svc, quietLogger())

	rec := serve(h, http.MethodGet, "/?channel_twitch_id=9", "")
	want := `{"entries":[{"chatter_login":"alice","balance":540},{"chatter_login":"bob","balance":300}],"unit_name":"coins"}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if len(svc.channels) != 1 || svc.channels[0] != "9" {
		t.Fatalf("channels = %v", svc.channels)
	}

	// Empty board: entries is [], never null.
	svc.res = slots.LeaderboardResult{UnitName: "coins"}
	rec = serve(h, http.MethodGet, "/?channel_twitch_id=9", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"entries":[],"unit_name":"coins"}` {
		t.Fatalf("empty: status %d body %s", rec.Code, rec.Body)
	}

	if rec := serve(h, http.MethodGet, "/", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing channel: status %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/?channel_twitch_id="+strings.Repeat("9", slots.MaxIDLen+1), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("long channel: status %d", rec.Code)
	}

	svc.err = errors.New("pq: secret detail")
	rec = serve(h, http.MethodGet, "/?channel_twitch_id=9", "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("service error: status %d body %s", rec.Code, rec.Body)
	}
}

// TestCurrencyTopRequiresBotHMAC drives the real api.CoreAPIClient through the
// HMAC middleware: a signed GET works, an unsigned one is refused. Not
// parallel: it sets an env var.
func TestCurrencyTopRequiresBotHMAC(t *testing.T) {
	const envKey = "TOP_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	t.Setenv(envKey, keyHex)

	svc := &fakeLeaderboard{res: slots.LeaderboardResult{
		Entries: []slots.LeaderboardEntry{{ChatterLogin: "alice", Balance: 5}}, UnitName: "beans",
	}}
	e := echo.New()
	g := e.Group("/api")
	g.GET(apilib.GetBotCurrencyTop, getCurrencyTopHandler(svc, quietLogger()), nivekmiddleware.NewHMACMiddleware(envKey))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	client, err := apilib.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.CurrencyTop(context.Background(), "9")
	if err != nil || got.UnitName != "beans" || len(got.Entries) != 1 || got.Entries[0] != (slots.LeaderboardEntry{ChatterLogin: "alice", Balance: 5}) {
		t.Fatalf("signed top = %+v, %v", got, err)
	}

	resp, err := http.Get(srv.URL + "/api" + apilib.GetBotCurrencyTop + "?channel_twitch_id=9")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		t.Fatalf("unsigned GET: status %d, want refused", resp.StatusCode)
	}
	if len(svc.channels) != 1 {
		t.Fatalf("service calls = %d, want 1 (signed only)", len(svc.channels))
	}
}

// TestCurrencyTopRegisteredWithBotAuth guards register.go: the route must be
// bound with botAuth, never public.
func TestCurrencyTopRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*e\.GET\(apilib\.GetBotCurrencyTop,.*, botAuth\)\s*$`)
	if !re.Match(src) {
		t.Error("register.go must register apilib.GetBotCurrencyTop with botAuth")
	}
}
