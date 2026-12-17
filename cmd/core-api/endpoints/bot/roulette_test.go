package bot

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

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

type fakeRouletteService struct {
	mu     sync.Mutex
	result slots.RouletteResult
	err    error
	spins  int
	bets   []int64
	sels   []slots.RouletteBet

	duringSpin      func()
	spinCtxErr      error
	spinHadDeadline bool
}

func (f *fakeRouletteService) SpinRoulette(ctx context.Context, _, _, _, _ string, bet int64, sel slots.RouletteBet) (slots.RouletteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spins++
	f.bets = append(f.bets, bet)
	f.sels = append(f.sels, sel)
	if f.duringSpin != nil {
		f.duringSpin()
	}
	f.spinCtxErr = ctx.Err()
	_, f.spinHadDeadline = ctx.Deadline()
	if f.spinCtxErr != nil {
		return slots.RouletteResult{}, f.spinCtxErr
	}
	return f.result, f.err
}

func rouletteResult(status string) slots.RouletteResult {
	r := slots.RouletteResult{Status: status, Bet: 100, Selection: slots.RouletteBet{Type: slots.RouletteBetRed},
		UnitName: "coins", DisplayName: "Alice", CreatedAt: spinAt, RefillAmount: 1000}
	switch status {
	case slots.RouletteResultWin:
		r.SpinID, r.Pocket, r.Color, r.Payout, r.NewBalance = "0123456789abcdef0123456789abcdef", 1, "red", 200, 1100
	case slots.RouletteResultLoss:
		r.SpinID, r.Pocket, r.Color, r.NewBalance = "fedcba9876543210fedcba9876543210", 0, "green", 900
	case slots.StatusInsufficientFunds:
		r.NewBalance = 4
	}
	return r
}

const rouletteBody = `{"channel_twitch_id":"9","channel_login":"somechannel","chatter_twitch_id":"42","chatter_login":"alice","chatter_display_name":"Alice","bet":100,"bet_type":"red","bet_value":"red"}`

func rouletteHandler(svc *fakeRouletteService) (echo.HandlerFunc, *fakeRelay, *fakePusher) {
	relay, pusher := &fakeRelay{}, &fakePusher{}
	return postRouletteSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), relay, pusher
}

func TestRouletteSpinValidation(t *testing.T) {
	t.Parallel()
	svc := &fakeRouletteService{result: rouletteResult(slots.RouletteResultWin)}
	h, relay, _ := rouletteHandler(svc)

	id := `"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice"`
	for _, body := range []string{
		`not json`,
		`{}`,
		`{"channel_twitch_id":"9","chatter_login":"alice","bet":10,"bet_type":"red","bet_value":"red"}`,
		`{` + id + `,"bet_type":"red","bet_value":"red"}`,                     // no bet
		`{` + id + `,"bet":0,"bet_type":"red","bet_value":"red"}`,             // zero bet
		`{` + id + `,"bet":-5,"bet_type":"red","bet_value":"red"}`,            // negative
		`{` + id + `,"bet":1000000000001,"bet_type":"red","bet_value":"red"}`, // > MaxAmount
		`{` + id + `,"bet":10}`, // no selection
		`{` + id + `,"bet":10,"bet_type":"green","bet_value":"green"}`,  // unknown type
		`{` + id + `,"bet":10,"bet_type":"straight","bet_value":"37"}`,  // off the wheel
		`{` + id + `,"bet":10,"bet_type":"straight","bet_value":"red"}`, // mismatched
		`{` + id + `,"bet":10,"bet_type":"red","bet_value":"black"}`,    // mismatched
		`{` + id + `,"bet":"10","bet_type":"red","bet_value":"red"}`,    // bet not a number
		`{` + id + `,"bet":10.5,"bet_type":"red","bet_value":"red"}`,    // fractional
		`{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"` + strings.Repeat("a", 51) + `","bet":10,"bet_type":"red","bet_value":"red"}`,
	} {
		if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d, want 400", body, rec.Code)
		}
	}
	if svc.spins != 0 || len(relay.ingests) != 0 {
		t.Fatalf("invalid requests reached the service (%d) or relay (%d)", svc.spins, len(relay.ingests))
	}
}

func TestRouletteSpinPassesBetAndSelection(t *testing.T) {
	t.Parallel()
	svc := &fakeRouletteService{result: rouletteResult(slots.RouletteResultLoss)}
	h, _, _ := rouletteHandler(svc)
	body := `{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice","bet":50,"bet_type":"straight","bet_value":"17"}`
	if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if fmt.Sprint(svc.bets) != "[50]" || svc.sels[0] != (slots.RouletteBet{Type: slots.RouletteBetStraight, Number: 17}) {
		t.Fatalf("bets=%v sels=%+v", svc.bets, svc.sels)
	}
}

// TestRouletteSpinEmitsOneOverlayEvent pins the exact overlay contract shared
// with the overlay PR: kind "roulette", id "roulette:<spin_id>", and exactly
// these payload fields with these JSON types.
func TestRouletteSpinEmitsOneOverlayEvent(t *testing.T) {
	t.Parallel()
	for _, status := range []string{slots.RouletteResultWin, slots.RouletteResultLoss} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			res := rouletteResult(status)
			svc := &fakeRouletteService{result: res}
			h, relay, pusher := rouletteHandler(svc)

			rec := serve(h, http.MethodPost, "/", rouletteBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			var got slots.RouletteSpinResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := slots.RouletteSpinResponse{Status: status, SpinID: res.SpinID, BetType: "red", BetValue: "red",
				Pocket: res.Pocket, Color: res.Color, Bet: 100, Payout: res.Payout, NewBalance: res.NewBalance,
				UnitName: "coins", RefillAmount: 1000}
			if got != want {
				t.Fatalf("response = %+v, want %+v", got, want)
			}

			if len(relay.ingests) != 1 {
				t.Fatalf("ingests = %d, want 1", len(relay.ingests))
			}
			in := relay.ingests[0]
			if in.Kind != "roulette" || in.TwitchMessageID != "roulette:"+res.SpinID || in.BroadcasterUserID != "9" {
				t.Fatalf("incoming = %+v", in)
			}
			if len(in.TwitchMessageID) > 64 {
				t.Fatalf("message id %d chars exceeds VARCHAR(64)", len(in.TwitchMessageID))
			}

			var payload map[string]any
			if err := json.Unmarshal(in.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			wantPayload := map[string]any{
				"spin_id": res.SpinID, "user": "Alice", "bet_type": "red", "bet_value": "red",
				"pocket": float64(res.Pocket), "color": res.Color, "result": status,
				"bet": float64(100), "payout": float64(res.Payout), "new_balance": float64(res.NewBalance),
				"unit_name": "coins", "created_at": "2026-12-05T12:00:00Z",
			}
			if fmt.Sprint(payload) != fmt.Sprint(wantPayload) {
				t.Fatalf("payload = %v\nwant      %v", payload, wantPayload)
			}
			// Types, not just values: numbers stay numbers, strings stay strings.
			for _, k := range []string{"pocket", "bet", "payout", "new_balance"} {
				if _, ok := payload[k].(float64); !ok {
					t.Errorf("%s is %T, want a JSON number", k, payload[k])
				}
			}
			for _, k := range []string{"spin_id", "user", "bet_type", "bet_value", "color", "result", "unit_name", "created_at"} {
				if _, ok := payload[k].(string); !ok {
					t.Errorf("%s is %T, want a JSON string", k, payload[k])
				}
			}

			if len(pusher.frames) != 1 || pusher.users[0] != 7 || pusher.frames[0].Type != overlayrelay.MsgEvent ||
				pusher.frames[0].Event == nil || pusher.frames[0].Event.Kind != overlayrelay.KindRoulette {
				t.Fatalf("pushes = %+v", pusher.frames)
			}
		})
	}
}

func TestRoulettePayloadStraightAndFallbackName(t *testing.T) {
	t.Parallel()
	res := rouletteResult(slots.RouletteResultLoss)
	res.Selection = slots.RouletteBet{Type: slots.RouletteBetStraight, Number: 0}
	res.DisplayName = "alice"
	p := roulettePayload(res)
	if p.BetType != "straight" || p.BetValue != "0" || p.User != "alice" || p.Result != "loss" || p.Payout != 0 {
		t.Fatalf("payload = %+v", p)
	}
}

func TestRouletteSpinNoEventWithoutSpin(t *testing.T) {
	t.Parallel()
	for _, status := range []string{slots.StatusInsufficientFunds, slots.StatusDisabled} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			svc := &fakeRouletteService{result: rouletteResult(status)}
			h, relay, pusher := rouletteHandler(svc)

			rec := serve(h, http.MethodPost, "/", rouletteBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			var got slots.RouletteSpinResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &got)
			if got.Status != status || got.SpinID != "" || got.Color != "" || got.Payout != 0 {
				t.Fatalf("response = %+v", got)
			}
			if len(relay.ingests) != 0 || len(pusher.frames) != 0 || len(relay.deviceChecks) != 0 {
				t.Fatalf("%s emitted overlay traffic: ingests=%d pushes=%d", status, len(relay.ingests), len(pusher.frames))
			}
		})
	}
}

func TestRouletteSpinServiceErrors(t *testing.T) {
	t.Parallel()
	svc := &fakeRouletteService{err: errors.New("db down")}
	h, relay, _ := rouletteHandler(svc)
	if rec := serve(h, http.MethodPost, "/", rouletteBody); rec.Code != http.StatusInternalServerError ||
		strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("service error: status %d body %s", rec.Code, rec.Body)
	}
	svc.err = fmt.Errorf("wrapped: %w", slots.ErrInvalidRequest)
	if rec := serve(h, http.MethodPost, "/", rouletteBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid-request error: status %d", rec.Code)
	}
	if len(relay.ingests) != 0 {
		t.Fatal("a failed spin must not emit an overlay event")
	}
}

func TestRouletteSpinIngestFailureStillReturnsResult(t *testing.T) {
	t.Parallel()
	for _, err := range []error{errors.New("insert failed"), overlayrelay.ErrUnknownBroadcaster} {
		svc := &fakeRouletteService{result: rouletteResult(slots.RouletteResultWin)}
		relay, pusher := &fakeRelay{err: err}, &fakePusher{}
		h := postRouletteSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())
		rec := serve(h, http.MethodPost, "/", rouletteBody)
		if rec.Code != http.StatusOK || len(pusher.frames) != 0 {
			t.Fatalf("%v: status %d, pushes %d", err, rec.Code, len(pusher.frames))
		}
	}
}

func TestEmitRouletteEventIdempotent(t *testing.T) {
	t.Parallel()
	relay, pusher := &fakeRelay{}, &fakePusher{}
	locks := overlayrelay.NewKeyedMutex()
	req := slots.RouletteSpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"}
	res := rouletteResult(slots.RouletteResultLoss)

	emitRouletteEvent(relay, pusher, locks, quietLogger(), req, res)
	emitRouletteEvent(relay, pusher, locks, quietLogger(), req, res)

	if len(relay.ingests) != 2 || relay.ingests[0].TwitchMessageID != relay.ingests[1].TwitchMessageID {
		t.Fatalf("ingests = %+v", relay.ingests)
	}
	if len(pusher.frames) != 1 {
		t.Fatalf("pushes = %d, want 1 (the repeat is isNew=false)", len(pusher.frames))
	}
}

func TestRouletteSpinOverlayGatedOnActiveDevice(t *testing.T) {
	t.Parallel()
	svc := &fakeRouletteService{result: rouletteResult(slots.RouletteResultLoss)}
	relay, pusher := &fakeRelay{noDevice: true}, &fakePusher{}
	h := postRouletteSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())
	if rec := serve(h, http.MethodPost, "/", rouletteBody); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if len(relay.deviceChecks) != 1 || len(relay.ingests) != 0 || len(pusher.frames) != 0 {
		t.Fatalf("no-device channel: checks=%v ingests=%d pushes=%d", relay.deviceChecks, len(relay.ingests), len(pusher.frames))
	}

	relay2, pusher2 := &fakeRelay{deviceErr: errors.New("db blip")}, &fakePusher{}
	h2 := postRouletteSpinHandler(svc, relay2, pusher2, overlayrelay.NewKeyedMutex(), quietLogger())
	if rec := serve(h2, http.MethodPost, "/", rouletteBody); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if len(relay2.ingests) != 1 || len(pusher2.frames) != 1 {
		t.Fatalf("device-lookup error must fail open: ingests=%d pushes=%d", len(relay2.ingests), len(pusher2.frames))
	}
}

// TestRouletteSpinSurvivesClientHangup: like !slots, a spin committing while
// the bot hangs up still commits, emits its event and returns its result.
func TestRouletteSpinSurvivesClientHangup(t *testing.T) {
	t.Parallel()
	res := rouletteResult(slots.RouletteResultWin)
	svc := &fakeRouletteService{result: res}
	h, relay, pusher := rouletteHandler(svc)

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.duringSpin = cancel

	rec := serveCtx(reqCtx, h, rouletteBody)
	if svc.spins != 1 || svc.spinCtxErr != nil || !svc.spinHadDeadline {
		t.Fatalf("spins=%d ctxErr=%v deadline=%v", svc.spins, svc.spinCtxErr, svc.spinHadDeadline)
	}
	if rec.Code != http.StatusOK || len(relay.ingests) != 1 || len(pusher.frames) != 1 {
		t.Fatalf("status %d ingests %d pushes %d", rec.Code, len(relay.ingests), len(pusher.frames))
	}
}

// TestRouletteRouteRequiresBotHMAC drives the real api.CoreAPIClient against
// the handler behind the HMAC middleware. Not parallel: it sets an env var.
func TestRouletteRouteRequiresBotHMAC(t *testing.T) {
	const envKey = "ROULETTE_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	t.Setenv(envKey, keyHex)

	svc := &fakeRouletteService{result: rouletteResult(slots.RouletteResultWin)}
	relay, pusher := &fakeRelay{}, &fakePusher{}
	e := echo.New()
	g := e.Group("/api")
	g.POST(apilib.PostBotRouletteSpin, postRouletteSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()),
		nivekmiddleware.NewHMACMiddleware(envKey))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	client, err := apilib.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.RouletteSpin(context.Background(), slots.RouletteSpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42",
		ChatterLogin: "alice", Bet: 100, BetType: "red", BetValue: "red"})
	if err != nil || got.Status != slots.RouletteResultWin || got.Payout != 200 || got.Pocket != 1 || got.Color != "red" {
		t.Fatalf("signed spin = %+v, %v", got, err)
	}

	resp, err := http.Post(srv.URL+"/api"+apilib.PostBotRouletteSpin, "application/json", strings.NewReader(rouletteBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		t.Fatalf("unsigned POST: status %d, want refused", resp.StatusCode)
	}
	if svc.spins != 1 {
		t.Fatalf("spins = %d, want 1 (only the signed call)", svc.spins)
	}
}

func TestRouletteRouteRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*e\.POST\(apilib\.PostBotRouletteSpin,.*, botAuth\)\s*$`)
	if !re.Match(src) {
		t.Fatal("register.go must register apilib.PostBotRouletteSpin with botAuth")
	}
}
