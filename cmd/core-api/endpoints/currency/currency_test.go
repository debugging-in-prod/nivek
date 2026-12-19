package currency

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// memSettings is an in-memory slots.SettingsStore keyed by channel id.
type memSettings struct {
	mu      sync.Mutex
	rows    map[string]slots.ChannelSettings
	writes  int
	failAll bool
}

func newMemSettings() *memSettings { return &memSettings{rows: map[string]slots.ChannelSettings{}} }

func (m *memSettings) LoadChannelSettings(_ context.Context, ch string) (slots.ChannelSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAll {
		return slots.ChannelSettings{}, false, errors.New("db down: secret detail")
	}
	r, ok := m.rows[ch]
	return r, ok, nil
}

func (m *memSettings) UpsertChannelSettings(_ context.Context, ch string, s slots.ChannelSettings) (slots.ChannelSettings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAll {
		return slots.ChannelSettings{}, errors.New("db down: secret detail")
	}
	m.writes++
	m.rows[ch] = s
	return s, nil
}

func quietLogger() logrus.FieldLogger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

type rig struct {
	store *memSettings
	get   echo.HandlerFunc
	put   echo.HandlerFunc

	savedMu sync.Mutex
	saved   []string // channels passed to the onSaved hook
}

func newRig() *rig {
	store := newMemSettings()
	svc := slots.NewCurrencySettingsServiceWithStore(store)
	r := &rig{store: store, get: getSettingsHandler(svc, quietLogger())}
	r.put = putSettingsHandler(svc, quietLogger(), func(ch string) {
		r.savedMu.Lock()
		defer r.savedMu.Unlock()
		r.saved = append(r.saved, ch)
	})
	return r
}

func (r *rig) hookCalls() []string {
	r.savedMu.Lock()
	defer r.savedMu.Unlock()
	return append([]string(nil), r.saved...)
}

func strPtr(s string) *string { return &s }

// call runs h as user (nil: no session user, as if the middleware were
// bypassed) and returns the recorder.
func call(t *testing.T, h echo.HandlerFunc, method, body string, user *userlib.User) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/currency/settings", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	if user != nil {
		c.Set("user", user)
	}
	if err := h(c); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) slots.ChannelSettingsResponse {
	t.Helper()
	var out slots.ChannelSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return out
}

const validBody = `{"unit_name":"  peanut   bucks ","start_balance":250,"slots_bet":5,"slots_odds":10,` +
	`"slots_payout":75,"slots_enabled":false,"channel_points_reward_id":" abc-123_DEF ","channel_points_per_coin":50}`

func TestCurrencySettingsDefaultsWhenNoRow(t *testing.T) {
	r := newRig()
	rec := call(t, r.get, http.MethodGet, "", &userlib.User{Id: 1, TwitchID: strPtr("111")})
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	// Exact wire shape: defaults match slots.DefaultSettings / the DB column
	// defaults, and channel points are off (null).
	want := `{"settings":{"unit_name":"coins","start_balance":100,"slots_bet":10,"slots_odds":20,` +
		`"slots_payout":200,"slots_enabled":true,"channel_points_reward_id":null,"channel_points_per_coin":100},"configured":false}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("defaults =\n%s\nwant\n%s", got, want)
	}
	if r.store.writes != 0 {
		t.Fatal("a GET wrote a row")
	}
}

func TestCurrencySettingsSaveAndRoundTrip(t *testing.T) {
	r := newRig()
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}

	rec := call(t, r.put, http.MethodPut, validBody, alice)
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	saved := decode(t, rec)
	want := slots.ChannelSettings{
		UnitName: "peanut bucks", StartBalance: 250, SlotsBet: 5, SlotsOdds: 10, SlotsPayout: 75,
		SlotsEnabled: false, ChannelPointsRewardID: strPtr("abc-123_DEF"), ChannelPointsPerCoin: 50,
	}
	assertSettings(t, "put", saved, want, true)

	got := decode(t, call(t, r.get, http.MethodGet, "", alice))
	assertSettings(t, "get after put", got, want, true)

	// Blank, null and missing reward ids all turn channel points off (NULL),
	// and a second save replaces the row (upsert).
	for _, rewardField := range []string{`"channel_points_reward_id":"   ",`, `"channel_points_reward_id":null,`, ``} {
		body := `{"unit_name":"coins","start_balance":0,"slots_bet":1,"slots_odds":2,"slots_payout":0,` +
			`"slots_enabled":true,` + rewardField + `"channel_points_per_coin":1}`
		rec := call(t, r.put, http.MethodPut, body, alice)
		if rec.Code != http.StatusOK {
			t.Fatalf("put %q = %d %s", rewardField, rec.Code, rec.Body)
		}
		off := slots.ChannelSettings{UnitName: "coins", StartBalance: 0, SlotsBet: 1, SlotsOdds: 2, SlotsPayout: 0,
			SlotsEnabled: true, ChannelPointsPerCoin: 1}
		assertSettings(t, "put "+rewardField, decode(t, rec), off, true)
		assertSettings(t, "get "+rewardField, decode(t, call(t, r.get, http.MethodGet, "", alice)), off, true)
		if !strings.Contains(rec.Body.String(), `"channel_points_reward_id":null`) {
			t.Fatalf("reward id should serialise as null: %s", rec.Body)
		}
	}
	if len(r.store.rows) != 1 {
		t.Fatalf("rows = %d, want 1 (upsert)", len(r.store.rows))
	}
}

func assertSettings(t *testing.T, label string, got slots.ChannelSettingsResponse, want slots.ChannelSettings, configured bool) {
	t.Helper()
	g, w := got.Settings, want
	sameReward := (g.ChannelPointsRewardID == nil && w.ChannelPointsRewardID == nil) ||
		(g.ChannelPointsRewardID != nil && w.ChannelPointsRewardID != nil && *g.ChannelPointsRewardID == *w.ChannelPointsRewardID)
	g.ChannelPointsRewardID, w.ChannelPointsRewardID = nil, nil
	if g != w || !sameReward || got.Configured != configured {
		t.Fatalf("%s: got %+v (reward %v, configured %v), want %+v (reward %v)", label,
			got.Settings, got.Settings.ChannelPointsRewardID, got.Configured, want, want.ChannelPointsRewardID)
	}
}

// TestCurrencySettingsScopedToSessionChannel: the channel always comes from
// the session, never from the body, so one broadcaster cannot read or write
// another's settings.
func TestCurrencySettingsScopedToSessionChannel(t *testing.T) {
	r := newRig()
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}
	mallory := &userlib.User{Id: 9, TwitchID: strPtr(" 999 ")}

	body := strings.Replace(validBody, `{`, `{"channel_twitch_id":"111","channel_id":"111",`, 1)
	if rec := call(t, r.put, http.MethodPut, body, mallory); rec.Code != http.StatusOK {
		t.Fatalf("mallory put = %d %s", rec.Code, rec.Body)
	}
	if _, ok := r.store.rows["111"]; ok {
		t.Fatal("mallory's body channel id was trusted")
	}
	if _, ok := r.store.rows["999"]; !ok {
		t.Fatalf("mallory's row not saved under the session channel: %v", r.store.rows)
	}
	if got := decode(t, call(t, r.get, http.MethodGet, "", alice)); got.Configured {
		t.Fatalf("alice sees mallory's settings: %+v", got)
	}
}

func TestCurrencySettingsRejects(t *testing.T) {
	noTwitch := &userlib.User{Id: 2}
	blankTwitch := &userlib.User{Id: 3, TwitchID: strPtr("  ")}
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}

	// with returns validBody with one field replaced (or removed for "").
	with := func(field, value string) string {
		var m map[string]json.RawMessage
		_ = json.Unmarshal([]byte(validBody), &m)
		if value == "" {
			delete(m, field)
		} else {
			m[field] = json.RawMessage(value)
		}
		b, _ := json.Marshal(m)
		return string(b)
	}

	for _, tc := range []struct {
		name    string
		user    *userlib.User
		method  string
		body    string
		want    int
		wantErr string
	}{
		{"get no user", nil, http.MethodGet, "", http.StatusUnauthorized, "unauthorized"},
		{"put no user", nil, http.MethodPut, validBody, http.StatusUnauthorized, "unauthorized"},
		{"get no twitch", noTwitch, http.MethodGet, "", http.StatusForbidden, "no linked twitch account"},
		{"put no twitch", noTwitch, http.MethodPut, validBody, http.StatusForbidden, "no linked twitch account"},
		{"put blank twitch", blankTwitch, http.MethodPut, validBody, http.StatusForbidden, "no linked twitch account"},
		{"bad json", alice, http.MethodPut, `{`, http.StatusBadRequest, "invalid request body"},
		{"string for number", alice, http.MethodPut, with("slots_bet", `"10"`), http.StatusBadRequest, "invalid request body"},
		{"fractional bet", alice, http.MethodPut, with("slots_bet", `1.5`), http.StatusBadRequest, "invalid request body"},
		{"missing unit", alice, http.MethodPut, with("unit_name", ""), http.StatusBadRequest, "unit_name is required"},
		{"blank unit", alice, http.MethodPut, with("unit_name", `" \t "`), http.StatusBadRequest, "unit_name must be"},
		{"control-only unit", alice, http.MethodPut, with("unit_name", `"\u0000\u0007"`), http.StatusBadRequest, "unit_name must be"},
		{"long unit", alice, http.MethodPut, with("unit_name", `"`+strings.Repeat("x", slots.MaxUnitNameLen+1)+`"`), http.StatusBadRequest, "unit_name must be"},
		{"missing start", alice, http.MethodPut, with("start_balance", ""), http.StatusBadRequest, "start_balance is required"},
		{"negative start", alice, http.MethodPut, with("start_balance", `-1`), http.StatusBadRequest, "start_balance must be"},
		{"huge start", alice, http.MethodPut, with("start_balance", `1000000000001`), http.StatusBadRequest, "start_balance must be"},
		{"missing bet", alice, http.MethodPut, with("slots_bet", ""), http.StatusBadRequest, "slots_bet is required"},
		{"zero bet", alice, http.MethodPut, with("slots_bet", `0`), http.StatusBadRequest, "slots_bet must be"},
		{"huge bet", alice, http.MethodPut, with("slots_bet", `1000000000001`), http.StatusBadRequest, "slots_bet must be"},
		{"missing odds", alice, http.MethodPut, with("slots_odds", ""), http.StatusBadRequest, "slots_odds is required"},
		{"odds 1", alice, http.MethodPut, with("slots_odds", `1`), http.StatusBadRequest, "slots_odds must be"},
		{"huge odds", alice, http.MethodPut, with("slots_odds", `1000001`), http.StatusBadRequest, "slots_odds must be"},
		{"missing payout", alice, http.MethodPut, with("slots_payout", ""), http.StatusBadRequest, "slots_payout is required"},
		{"negative payout", alice, http.MethodPut, with("slots_payout", `-5`), http.StatusBadRequest, "slots_payout must be"},
		{"missing enabled", alice, http.MethodPut, with("slots_enabled", ""), http.StatusBadRequest, "slots_enabled is required"},
		{"null enabled", alice, http.MethodPut, with("slots_enabled", `null`), http.StatusBadRequest, "slots_enabled is required"},
		{"reward spaces", alice, http.MethodPut, with("channel_points_reward_id", `"two words"`), http.StatusBadRequest, "channel_points_reward_id may only"},
		{"reward long", alice, http.MethodPut, with("channel_points_reward_id", `"`+strings.Repeat("a", slots.MaxRewardIDLen+1)+`"`), http.StatusBadRequest, "channel_points_reward_id must be"},
		{"missing rate", alice, http.MethodPut, with("channel_points_per_coin", ""), http.StatusBadRequest, "channel_points_per_coin is required"},
		{"zero rate", alice, http.MethodPut, with("channel_points_per_coin", `0`), http.StatusBadRequest, "channel_points_per_coin must be"},
		{"huge rate", alice, http.MethodPut, with("channel_points_per_coin", `1000000001`), http.StatusBadRequest, "channel_points_per_coin must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			h := map[string]echo.HandlerFunc{http.MethodGet: r.get, http.MethodPut: r.put}[tc.method]
			rec := call(t, h, tc.method, tc.body, tc.user)
			if rec.Code != tc.want {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if !strings.HasPrefix(body["error"], tc.wantErr) {
				t.Fatalf("error = %q, want prefix %q", body["error"], tc.wantErr)
			}
			if r.store.writes != 0 {
				t.Fatalf("rejected request wrote %d rows", r.store.writes)
			}
			if calls := r.hookCalls(); len(calls) != 0 {
				t.Fatalf("rejected request ran the save hook: %v", calls)
			}
		})
	}
}

// A successful save runs the subscription-sync hook once, with the session
// channel (never a channel from the body); a failed save does not run it, and
// a panicking hook cannot fail a save that already committed.
func TestCurrencySettingsSaveRunsHook(t *testing.T) {
	r := newRig()
	mallory := &userlib.User{Id: 9, TwitchID: strPtr(" 999 ")}
	body := strings.Replace(validBody, `{`, `{"channel_twitch_id":"111",`, 1)
	if rec := call(t, r.put, http.MethodPut, body, mallory); rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	if calls := r.hookCalls(); len(calls) != 1 || calls[0] != "999" {
		t.Fatalf("hook calls = %v, want [999]", calls)
	}
	if rec := call(t, r.get, http.MethodGet, "", mallory); rec.Code != http.StatusOK || len(r.hookCalls()) != 1 {
		t.Fatalf("a GET ran the hook: %v", r.hookCalls())
	}

	r.store.failAll = true
	if rec := call(t, r.put, http.MethodPut, validBody, mallory); rec.Code != http.StatusInternalServerError || len(r.hookCalls()) != 1 {
		t.Fatalf("failed save: status %d hook calls %v", rec.Code, r.hookCalls())
	}

	store := newMemSettings()
	panicky := putSettingsHandler(slots.NewCurrencySettingsServiceWithStore(store), quietLogger(), func(string) { panic("boom") })
	if rec := call(t, panicky, http.MethodPut, validBody, mallory); rec.Code != http.StatusOK || store.writes != 1 {
		t.Fatalf("panicking hook: status %d writes %d", rec.Code, store.writes)
	}
	nilHook := putSettingsHandler(slots.NewCurrencySettingsServiceWithStore(newMemSettings()), quietLogger(), nil)
	if rec := call(t, nilHook, http.MethodPut, validBody, mallory); rec.Code != http.StatusOK {
		t.Fatalf("nil hook: status %d", rec.Code)
	}
}

func TestCurrencySettings5xxHidesDetail(t *testing.T) {
	r := newRig()
	r.store.failAll = true
	alice := &userlib.User{Id: 1, TwitchID: strPtr("111")}
	for _, rec := range []*httptest.ResponseRecorder{
		call(t, r.get, http.MethodGet, "", alice),
		call(t, r.put, http.MethodPut, validBody, alice),
	} {
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("status = %d %s", rec.Code, rec.Body)
		}
	}
}

// TestCurrencyRoutesRegisteredAuthenticated guards register.go: the dashboard
// settings routes are session-only, never public or bot-HMAC.
func TestCurrencyRoutesRegisteredAuthenticated(t *testing.T) {
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		`e\.GET\(apilib\.GetCurrencySettings,`,
		`e\.PUT\(apilib\.PutCurrencySettings,`,
	} {
		re := regexp.MustCompile(`(?m)^\s*` + route + `.*, authenticated\)\s*$`)
		if !re.Match(src) {
			t.Errorf("register.go must register %s with authenticated", route)
		}
	}
}
