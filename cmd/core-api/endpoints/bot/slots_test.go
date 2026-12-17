package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

type fakeSlotsService struct {
	mu      sync.Mutex
	result  slots.SpinResult
	balance slots.BalanceResult
	refill  slots.RefillResult
	err     error
	spins   int
	refills int
	bets    []int64 // bet passed to each Spin (0 = channel default)

	// duringSpin, if set, runs inside Spin before the "commit", e.g. to
	// cancel the HTTP request the way a bot hanging up does.
	duringSpin func()
	// spinCtxErr / spinHadDeadline record the context Spin saw at commit.
	spinCtxErr      error
	spinHadDeadline bool
}

// Spin behaves like the real one for context purposes: the ledger write goes
// through the context, so a cancelled context fails the transaction.
func (f *fakeSlotsService) Spin(ctx context.Context, _, _, _, _ string, bet int64) (slots.SpinResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spins++
	f.bets = append(f.bets, bet)
	if f.duringSpin != nil {
		f.duringSpin()
	}
	f.spinCtxErr = ctx.Err()
	_, f.spinHadDeadline = ctx.Deadline()
	if f.spinCtxErr != nil {
		return slots.SpinResult{}, f.spinCtxErr
	}
	return f.result, f.err
}

func (f *fakeSlotsService) Balance(_ context.Context, _, _, _ string) (slots.BalanceResult, error) {
	return f.balance, f.err
}

func (f *fakeSlotsService) Refill(_ context.Context, _, _, _ string) (slots.RefillResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refills++
	return f.refill, f.err
}

// fakeRelay dedupes on twitch_message_id like the overlay_event unique
// constraint does.
// By default the broadcaster has an active overlay device.
type fakeRelay struct {
	mu      sync.Mutex
	seen    map[string]bool
	ingests []overlayrelay.Incoming
	err     error

	noDevice     bool
	deviceErr    error
	deviceChecks []string
}

func (f *fakeRelay) HasActiveDevice(broadcasterTwitchID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deviceChecks = append(f.deviceChecks, broadcasterTwitchID)
	if f.deviceErr != nil {
		return false, f.deviceErr
	}
	return !f.noDevice, nil
}

func (f *fakeRelay) Ingest(in overlayrelay.Incoming) (overlayrelay.Event, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingests = append(f.ingests, in)
	if f.err != nil {
		return overlayrelay.Event{}, false, f.err
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if f.seen[in.TwitchMessageID] {
		return overlayrelay.Event{}, false, nil
	}
	f.seen[in.TwitchMessageID] = true
	return overlayrelay.Event{UserId: 7, Seq: int64(len(f.seen)), TwitchMessageId: in.TwitchMessageID, Kind: in.Kind, Payload: in.Payload}, true, nil
}

type fakePusher struct {
	mu     sync.Mutex
	frames []overlayrelay.ServerFrame
	users  []int
}

func (f *fakePusher) Push(userID int, frame overlayrelay.ServerFrame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users = append(f.users, userID)
	f.frames = append(f.frames, frame)
}

func quietLogger() logrus.FieldLogger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

var spinAt = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func spinResult(status string) slots.SpinResult {
	r := slots.SpinResult{Status: status, Bet: 10, UnitName: "coins", DisplayName: "Alice", CreatedAt: spinAt,
		DefaultBet: 10, RefillAmount: 1000}
	switch status {
	case slots.StatusWin:
		r.SpinID, r.Symbols, r.Payout, r.NewBalance = "0123456789abcdef0123456789abcdef", [3]string{"seven", "seven", "seven"}, 200, 290
	case slots.StatusLose:
		r.SpinID, r.Symbols, r.NewBalance = "fedcba9876543210fedcba9876543210", [3]string{"cherry", "lemon", "bell"}, 90
	case slots.StatusInsufficientFunds:
		r.NewBalance = 4
	}
	return r
}

const spinBody = `{"channel_twitch_id":"9","channel_login":"somechannel","chatter_twitch_id":"42","chatter_login":"alice","chatter_display_name":"Alice"}`

func TestSlotsSpinValidation(t *testing.T) {
	t.Parallel()
	svc := &fakeSlotsService{result: spinResult(slots.StatusWin)}
	relay := &fakeRelay{}
	h := postSlotsSpinHandler(svc, relay, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())

	for _, body := range []string{
		`not json`,
		`{}`,
		`{"channel_twitch_id":"9","chatter_login":"alice"}`,
		`{"chatter_twitch_id":"42","chatter_login":"alice"}`,
		`{"channel_twitch_id":"9","chatter_twitch_id":"42"}`,
		`{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"` + strings.Repeat("a", 51) + `"}`,
	} {
		if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d, want 400", body, rec.Code)
		}
	}
	if svc.spins != 0 || len(relay.ingests) != 0 {
		t.Fatalf("invalid requests reached the service (%d) or relay (%d)", svc.spins, len(relay.ingests))
	}
}

func TestSlotsSpinEmitsOneOverlayEvent(t *testing.T) {
	t.Parallel()
	for _, status := range []string{slots.StatusWin, slots.StatusLose} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			res := spinResult(status)
			svc := &fakeSlotsService{result: res}
			relay, pusher := &fakeRelay{}, &fakePusher{}
			h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

			rec := serve(h, http.MethodPost, "/", spinBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			var got slots.SpinResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := slots.SpinResponse{Status: status, Symbols: res.Symbols[:], Bet: 10, Payout: res.Payout,
				NewBalance: res.NewBalance, UnitName: "coins", SpinID: res.SpinID, DefaultBet: 10, RefillAmount: 1000}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("response = %+v, want %+v", got, want)
			}

			if len(relay.ingests) != 1 {
				t.Fatalf("ingests = %d, want 1", len(relay.ingests))
			}
			in := relay.ingests[0]
			if in.Kind != overlayrelay.KindSlots || in.TwitchMessageID != "slots:"+res.SpinID || in.BroadcasterUserID != "9" {
				t.Fatalf("incoming = %+v", in)
			}
			if len(in.TwitchMessageID) > 64 {
				t.Fatalf("message id %d chars exceeds VARCHAR(64)", len(in.TwitchMessageID))
			}

			// The exact overlay contract.
			var payload map[string]any
			if err := json.Unmarshal(in.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			wantPayload := map[string]any{
				"spin_id": res.SpinID, "user_id": "42", "user_login": "alice", "user_name": "Alice",
				"result": status, "symbols": []any{res.Symbols[0], res.Symbols[1], res.Symbols[2]},
				"bet": float64(10), "payout": float64(res.Payout), "new_balance": float64(res.NewBalance),
				"unit_name": "coins", "created_at": "2026-12-05T12:00:00Z",
			}
			if fmt.Sprint(payload) != fmt.Sprint(wantPayload) {
				t.Fatalf("payload = %v\nwant      %v", payload, wantPayload)
			}

			if len(pusher.frames) != 1 || pusher.users[0] != 7 || pusher.frames[0].Type != overlayrelay.MsgEvent ||
				pusher.frames[0].Event == nil || pusher.frames[0].Event.Kind != overlayrelay.KindSlots {
				t.Fatalf("pushes = %+v", pusher.frames)
			}
		})
	}
}

func TestSlotsSpinNoEventWithoutSpin(t *testing.T) {
	t.Parallel()
	for _, status := range []string{slots.StatusInsufficientFunds, slots.StatusDisabled} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			svc := &fakeSlotsService{result: spinResult(status)}
			relay, pusher := &fakeRelay{}, &fakePusher{}
			h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

			rec := serve(h, http.MethodPost, "/", spinBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			var got slots.SpinResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &got)
			if got.Status != status || got.SpinID != "" || len(got.Symbols) != 0 || got.Payout != 0 {
				t.Fatalf("response = %+v", got)
			}
			if len(relay.ingests) != 0 || len(pusher.frames) != 0 {
				t.Fatalf("%s emitted overlay traffic: ingests=%d pushes=%d", status, len(relay.ingests), len(pusher.frames))
			}
		})
	}
}

func TestSlotsSpinBet(t *testing.T) {
	t.Parallel()
	withBet := func(bet string) string {
		return `{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice","bet":` + bet + `}`
	}

	t.Run("omitted is the channel default, explicit is passed through", func(t *testing.T) {
		t.Parallel()
		svc := &fakeSlotsService{result: spinResult(slots.StatusLose)}
		h := postSlotsSpinHandler(svc, &fakeRelay{}, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())
		for _, body := range []string{spinBody, withBet("null"), withBet("1"), withBet("7"), withBet(fmt.Sprint(slots.MaxAmount))} {
			if rec := serve(h, http.MethodPost, "/", body); rec.Code != http.StatusOK {
				t.Fatalf("body %s: status %d", body, rec.Code)
			}
		}
		if got := fmt.Sprint(svc.bets); got != fmt.Sprintf("[0 0 1 7 %d]", slots.MaxAmount) {
			t.Fatalf("bets = %s", got)
		}
	})

	t.Run("out of range is 400 and never spins", func(t *testing.T) {
		t.Parallel()
		svc := &fakeSlotsService{result: spinResult(slots.StatusWin)}
		relay := &fakeRelay{}
		h := postSlotsSpinHandler(svc, relay, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())
		for _, bet := range []string{"0", "-1", "-100", fmt.Sprint(slots.MaxAmount + 1), "9223372036854775807", "99999999999999999999", "1.5", `"5"`} {
			if rec := serve(h, http.MethodPost, "/", withBet(bet)); rec.Code != http.StatusBadRequest {
				t.Errorf("bet %s: status %d, want 400", bet, rec.Code)
			}
		}
		if svc.spins != 0 || len(relay.ingests) != 0 {
			t.Fatalf("invalid bets reached the service (%d) or relay (%d)", svc.spins, len(relay.ingests))
		}
	})

	t.Run("service-side invalid bet is 400", func(t *testing.T) {
		t.Parallel()
		svc := &fakeSlotsService{err: fmt.Errorf("slots spin: %w", slots.ErrInvalidRequest)}
		h := postSlotsSpinHandler(svc, &fakeRelay{}, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())
		if rec := serve(h, http.MethodPost, "/", withBet("5")); rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
	})

	t.Run("bet over balance: insufficient with requested bet, no overlay", func(t *testing.T) {
		t.Parallel()
		res := spinResult(slots.StatusInsufficientFunds)
		res.Bet = 50
		svc := &fakeSlotsService{result: res}
		relay, pusher := &fakeRelay{}, &fakePusher{}
		h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())
		rec := serve(h, http.MethodPost, "/", withBet("50"))
		var got slots.SpinResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("status %d: %v", rec.Code, err)
		}
		if got.Status != slots.StatusInsufficientFunds || got.Bet != 50 || got.NewBalance != 4 || got.DefaultBet != 10 || got.RefillAmount != 1000 {
			t.Fatalf("response = %+v", got)
		}
		if len(relay.ingests) != 0 || len(pusher.frames) != 0 {
			t.Fatal("insufficient custom bet emitted overlay traffic")
		}
	})
}

func TestSlotsRefillHandler(t *testing.T) {
	t.Parallel()
	const body = `{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice"}`
	for _, res := range []slots.RefillResult{
		{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "coins"},
		{Status: slots.StatusNotEmpty, Balance: 37, UnitName: "coins"},
		{Status: slots.StatusDisabled, UnitName: "coins"},
	} {
		svc := &fakeSlotsService{refill: res}
		h := postSlotsRefillHandler(svc, quietLogger())
		rec := serve(h, http.MethodPost, "/", body)
		var got slots.RefillResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %v", res.Status, rec.Code, err)
		}
		want := slots.RefillResponse{Status: res.Status, Balance: res.Balance, Amount: res.Amount, UnitName: res.UnitName}
		if got != want {
			t.Fatalf("response = %+v, want %+v", got, want)
		}
	}

	svc := &fakeSlotsService{}
	h := postSlotsRefillHandler(svc, quietLogger())
	for _, bad := range []string{`not json`, `{}`, `{"channel_twitch_id":"9","chatter_twitch_id":"42"}`} {
		if rec := serve(h, http.MethodPost, "/", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d, want 400", bad, rec.Code)
		}
	}
	if svc.refills != 0 {
		t.Fatalf("invalid refill requests reached the service: %d", svc.refills)
	}

	svc.err = errors.New("db down: secret detail")
	rec := serve(h, http.MethodPost, "/", body)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("service error: status %d body %s", rec.Code, rec.Body)
	}
}

func TestSlotsSpinServiceErrorIs500(t *testing.T) {
	t.Parallel()
	svc := &fakeSlotsService{err: errors.New("db down: secret detail")}
	relay := &fakeRelay{}
	h := postSlotsSpinHandler(svc, relay, &fakePusher{}, overlayrelay.NewKeyedMutex(), quietLogger())
	rec := serve(h, http.MethodPost, "/", spinBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if len(relay.ingests) != 0 {
		t.Fatal("failed spin must not reach the overlay")
	}
}

func TestSlotsSpinIngestFailureStillReturnsResult(t *testing.T) {
	t.Parallel()
	for _, ingestErr := range []error{errors.New("insert failed"), overlayrelay.ErrUnknownBroadcaster} {
		svc := &fakeSlotsService{result: spinResult(slots.StatusWin)}
		relay, pusher := &fakeRelay{err: ingestErr}, &fakePusher{}
		h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

		rec := serve(h, http.MethodPost, "/", spinBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("%v: status %d, want 200 (the spin is already paid)", ingestErr, rec.Code)
		}
		var got slots.SpinResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if got.Status != slots.StatusWin || got.NewBalance != 290 {
			t.Fatalf("%v: response = %+v", ingestErr, got)
		}
		if svc.spins != 1 || len(pusher.frames) != 0 {
			t.Fatalf("%v: spins=%d pushes=%d", ingestErr, svc.spins, len(pusher.frames))
		}
	}
}

func TestEmitSlotsEventIdempotent(t *testing.T) {
	t.Parallel()
	relay, pusher := &fakeRelay{}, &fakePusher{}
	locks := overlayrelay.NewKeyedMutex()
	req := slots.SpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"}
	res := spinResult(slots.StatusLose)

	emitSlotsEvent(relay, pusher, locks, quietLogger(), req, res)
	emitSlotsEvent(relay, pusher, locks, quietLogger(), req, res)

	if len(relay.ingests) != 2 || relay.ingests[0].TwitchMessageID != relay.ingests[1].TwitchMessageID {
		t.Fatalf("ingests = %+v", relay.ingests)
	}
	if len(pusher.frames) != 1 {
		t.Fatalf("pushes = %d, want 1 (the repeat is isNew=false)", len(pusher.frames))
	}
}

// serveCtx is serve with a caller-controlled request context.
func serveCtx(ctx context.Context, h echo.HandlerFunc, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	_ = h(echo.New().NewContext(req, rec))
	return rec
}

// TestSlotsSpinSurvivesClientHangup: the bot gives up after its own timeout.
// A spin that is committing when that happens must still commit, emit its
// overlay event, and produce the result. Before the fix the request
// cancellation reached Spin, the handler returned 500, and the event was lost.
func TestSlotsSpinSurvivesClientHangup(t *testing.T) {
	t.Parallel()
	cases := map[string]func(cancel context.CancelFunc, svc *fakeSlotsService){
		// The bot hung up before core-api got to Spin.
		"cancelled before spin": func(cancel context.CancelFunc, _ *fakeSlotsService) { cancel() },
		// The bot hung up while the spin transaction was running.
		"cancelled during spin": func(cancel context.CancelFunc, svc *fakeSlotsService) { svc.duringSpin = cancel },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := spinResult(slots.StatusWin)
			svc := &fakeSlotsService{result: res}
			relay, pusher := &fakeRelay{}, &fakePusher{}
			h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

			reqCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			setup(cancel, svc)

			rec := serveCtx(reqCtx, h, spinBody)
			if reqCtx.Err() == nil {
				t.Fatal("test setup: request context was never cancelled")
			}
			if svc.spins != 1 {
				t.Fatalf("spins = %d, want exactly 1", svc.spins)
			}
			if svc.spinCtxErr != nil {
				t.Fatalf("Spin saw a cancelled context (%v); it must be detached from the request", svc.spinCtxErr)
			}
			if !svc.spinHadDeadline {
				t.Fatal("detached Spin context must still be bounded by a deadline")
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200 for a committed spin: %s", rec.Code, rec.Body)
			}
			var got slots.SpinResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Status != slots.StatusWin || got.SpinID != res.SpinID || got.NewBalance != res.NewBalance {
				t.Fatalf("response = %+v", got)
			}
			if len(relay.ingests) != 1 || relay.ingests[0].TwitchMessageID != "slots:"+res.SpinID {
				t.Fatalf("ingests = %+v, want the committed spin's event", relay.ingests)
			}
			if len(pusher.frames) != 1 {
				t.Fatalf("pushes = %d, want 1", len(pusher.frames))
			}
		})
	}
}

func TestSlotsSpinOverlayGatedOnActiveDevice(t *testing.T) {
	t.Parallel()

	t.Run("no device: no row, no push, result still returned", func(t *testing.T) {
		t.Parallel()
		svc := &fakeSlotsService{result: spinResult(slots.StatusLose)}
		relay, pusher := &fakeRelay{noDevice: true}, &fakePusher{}
		h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

		rec := serve(h, http.MethodPost, "/", spinBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		if len(relay.deviceChecks) != 1 || relay.deviceChecks[0] != "9" {
			t.Fatalf("device checks = %v, want [9]", relay.deviceChecks)
		}
		if len(relay.ingests) != 0 || len(pusher.frames) != 0 {
			t.Fatalf("no-device channel got overlay traffic: ingests=%d pushes=%d", len(relay.ingests), len(pusher.frames))
		}
	})

	t.Run("lookup error fails open", func(t *testing.T) {
		t.Parallel()
		svc := &fakeSlotsService{result: spinResult(slots.StatusWin)}
		relay, pusher := &fakeRelay{deviceErr: errors.New("db blip")}, &fakePusher{}
		h := postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger())

		rec := serve(h, http.MethodPost, "/", spinBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		if len(relay.ingests) != 1 || len(pusher.frames) != 1 {
			t.Fatalf("device-lookup error must not drop the event: ingests=%d pushes=%d", len(relay.ingests), len(pusher.frames))
		}
	})
}

func TestSlotsPayloadFallsBackToLoginForName(t *testing.T) {
	t.Parallel()
	res := spinResult(slots.StatusLose)
	res.DisplayName = "alice"
	p := slotsPayload(slots.SpinRequest{ChatterTwitchID: "42", ChatterLogin: "alice"}, res)
	if p.UserName != "alice" || len(p.Symbols) != 3 || p.Payout != 0 || p.Result != "lose" {
		t.Fatalf("payload = %+v", p)
	}
}

func TestCurrencyBalanceHandler(t *testing.T) {
	t.Parallel()
	svc := &fakeSlotsService{balance: slots.BalanceResult{Balance: 100, UnitName: "coins"}}
	h := postCurrencyBalanceHandler(svc, quietLogger())

	rec := serve(h, http.MethodPost, "/", `{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice"}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"balance":100,"unit_name":"coins"}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if rec := serve(h, http.MethodPost, "/", `{"channel_twitch_id":"9"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing fields: status %d", rec.Code)
	}
	svc.err = errors.New("boom")
	if rec := serve(h, http.MethodPost, "/", `{"channel_twitch_id":"9","chatter_twitch_id":"42","chatter_login":"alice"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("service error: status %d", rec.Code)
	}
}

// TestSlotsRoutesRequireBotHMAC drives the real api.CoreAPIClient against the
// handlers behind the same HMAC middleware register.go uses: signed calls
// succeed, unsigned ones are refused. Not parallel: it sets an env var.
func TestSlotsRoutesRequireBotHMAC(t *testing.T) {
	const envKey = "SLOTS_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	t.Setenv(envKey, keyHex)

	svc := &fakeSlotsService{result: spinResult(slots.StatusWin), balance: slots.BalanceResult{Balance: 5, UnitName: "beans"},
		refill: slots.RefillResult{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "beans"}}
	relay, pusher := &fakeRelay{}, &fakePusher{}
	e := echo.New()
	g := e.Group("/api")
	auth := nivekmiddleware.NewHMACMiddleware(envKey)
	g.POST(apilib.PostBotSlotsSpin, postSlotsSpinHandler(svc, relay, pusher, overlayrelay.NewKeyedMutex(), quietLogger()), auth)
	g.POST(apilib.PostBotCurrencyBalance, postCurrencyBalanceHandler(svc, quietLogger()), auth)
	g.POST(apilib.PostBotSlotsRefill, postSlotsRefillHandler(svc, quietLogger()), auth)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	client, err := apilib.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	spin, err := client.SlotsSpin(ctx, slots.SpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"})
	if err != nil || spin.Status != slots.StatusWin || spin.Payout != 200 || len(spin.Symbols) != 3 {
		t.Fatalf("signed spin = %+v, %v", spin, err)
	}
	bal, err := client.CurrencyBalance(ctx, slots.BalanceRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"})
	if err != nil || bal.Balance != 5 || bal.UnitName != "beans" {
		t.Fatalf("signed balance = %+v, %v", bal, err)
	}
	refill, err := client.SlotsRefill(ctx, slots.RefillRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice"})
	if err != nil || refill != (slots.RefillResponse{Status: slots.StatusRefilled, Balance: 1000, Amount: 1000, UnitName: "beans"}) {
		t.Fatalf("signed refill = %+v, %v", refill, err)
	}
	// A custom bet travels through the real client to the service.
	bet := int64(7)
	if _, err := client.SlotsSpin(ctx, slots.SpinRequest{ChannelTwitchID: "9", ChatterTwitchID: "42", ChatterLogin: "alice", Bet: &bet}); err != nil {
		t.Fatalf("signed custom-bet spin: %v", err)
	}

	for _, path := range []string{apilib.PostBotSlotsSpin, apilib.PostBotCurrencyBalance, apilib.PostBotSlotsRefill} {
		resp, err := http.Post(srv.URL+"/api"+path, "application/json", strings.NewReader(spinBody))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Fatalf("unsigned POST %s: status %d, want refused", path, resp.StatusCode)
		}
	}
	if svc.spins != 2 || svc.refills != 1 {
		t.Fatalf("spins = %d, refills = %d, want 2 and 1 (only the signed calls)", svc.spins, svc.refills)
	}
	if fmt.Sprint(svc.bets) != "[0 7]" {
		t.Fatalf("bets reaching the service = %v, want [0 7]", svc.bets)
	}
}

// TestSlotsRoutesRegisteredWithBotAuth guards register.go: every slots route
// must be bound with botAuth, never public.
func TestSlotsRoutesRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PostBotSlotsSpin", "PostBotCurrencyBalance", "PostBotSlotsRefill"} {
		re := regexp.MustCompile(`(?m)^\s*e\.POST\(apilib\.` + name + `,.*, botAuth\)\s*$`)
		if !re.Match(src) {
			t.Errorf("register.go must register apilib.%s with botAuth", name)
		}
	}
}
