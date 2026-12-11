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
	"time"

	"github.com/labstack/echo/v4"
	apilib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// fakeGoalStore is an in-memory goalStore with canned errors.
type fakeGoalStore struct {
	mu sync.Mutex

	display      bitsgoals.Goal
	displayFound bool
	displayErr   error
	since        time.Time

	top    []bitsgoals.Contributor
	topErr error
	limits []int

	createErr error
	created   []bitsgoals.CreateRequest

	active      bitsgoals.Goal
	activeFound bool
	activeErr   error

	cancelErr error
	cancelled []string
}

func (f *fakeGoalStore) CreateGoal(_ context.Context, ch, title string, target int64, key string) (bitsgoals.Goal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, bitsgoals.CreateRequest{ChannelTwitchID: ch, Title: title, Target: target, EffectKey: key})
	if f.createErr != nil {
		return bitsgoals.Goal{}, f.createErr
	}
	return bitsgoals.Goal{ID: 7, ChannelTwitchID: ch, Title: title, Target: target, EffectKey: key, Status: bitsgoals.StatusActive}, nil
}

func (f *fakeGoalStore) GetActive(context.Context, string) (bitsgoals.Goal, bool, error) {
	return f.active, f.activeFound, f.activeErr
}

func (f *fakeGoalStore) Cancel(_ context.Context, ch string) (bitsgoals.Goal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, ch)
	if f.cancelErr != nil {
		return bitsgoals.Goal{}, f.cancelErr
	}
	g := f.active
	g.Status = bitsgoals.StatusCancelled
	return g, nil
}

func (f *fakeGoalStore) TopContributors(_ context.Context, _ int64, limit int) ([]bitsgoals.Contributor, error) {
	f.limits = append(f.limits, limit)
	return f.top, f.topErr
}

func (f *fakeGoalStore) GetDisplay(_ context.Context, _ string, since time.Time) (bitsgoals.Goal, bool, error) {
	f.since = since
	return f.display, f.displayFound, f.displayErr
}

var goalNow = time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return out
}

func TestGoalStatusHandler(t *testing.T) {
	t.Parallel()
	active := bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 250, Status: bitsgoals.StatusActive, EffectKey: "chaos"}
	top := []bitsgoals.Contributor{
		{ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 120},
		{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 90, Anonymous: true},
	}

	t.Run("active with top", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{display: active, displayFound: true, top: top}
		rec := serve(getGoalStatusHandler(store, func() time.Time { return goalNow }, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		got := decodeJSON[bitsgoals.StatusResponse](t, rec)
		if got.Goal == nil || got.Goal.ID != 9 || got.Goal.Current != 250 || fmt.Sprint(got.Top) != fmt.Sprint(top) {
			t.Fatalf("body = %+v", got)
		}
		if !strings.Contains(rec.Body.String(), `"anonymous":true`) {
			t.Fatalf("anonymous flag missing from JSON: %s", rec.Body)
		}
		if !store.since.Equal(goalNow.Add(-overlayrelay.GoalStateUnlockedWindow)) {
			t.Fatalf("unlocked window since = %v", store.since)
		}
		if len(store.limits) != 1 || store.limits[0] != bitsgoals.ChatTopContributors {
			t.Fatalf("top limits = %v", store.limits)
		}
	})

	t.Run("recently unlocked skips top", func(t *testing.T) {
		t.Parallel()
		unlocked := active
		unlocked.Status, unlocked.Current = bitsgoals.StatusUnlocked, 520
		store := &fakeGoalStore{display: unlocked, displayFound: true, top: top}
		rec := serve(getGoalStatusHandler(store, time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		got := decodeJSON[bitsgoals.StatusResponse](t, rec)
		if rec.Code != http.StatusOK || got.Goal == nil || got.Goal.Status != bitsgoals.StatusUnlocked || got.Top == nil || len(got.Top) != 0 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		if len(store.limits) != 0 {
			t.Fatal("top contributors queried for an unlocked goal")
		}
	})

	t.Run("none", func(t *testing.T) {
		t.Parallel()
		rec := serve(getGoalStatusHandler(&fakeGoalStore{}, time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"goal":null,"top":[]}` {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
	})

	t.Run("bad channel", func(t *testing.T) {
		t.Parallel()
		h := getGoalStatusHandler(&fakeGoalStore{}, time.Now, quietLogger())
		for _, target := range []string{"/", "/?channel_twitch_id=" + strings.Repeat("9", bitsgoals.MaxIDLen+1)} {
			if rec := serve(h, http.MethodGet, target, ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d", target, rec.Code)
			}
		}
	})

	t.Run("errors are 500 without detail", func(t *testing.T) {
		t.Parallel()
		for name, store := range map[string]*fakeGoalStore{
			"display": {displayErr: errors.New("pq: secret detail")},
			"top":     {display: active, displayFound: true, topErr: errors.New("pq: secret detail")},
		} {
			rec := serve(getGoalStatusHandler(store, time.Now, quietLogger()), http.MethodGet, "/?channel_twitch_id=9", "")
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body)
			}
		}
	})
}

func TestGoalCreateHandler(t *testing.T) {
	t.Parallel()
	body := `{"channel_twitch_id":"9","target":500,"effect_key":" Chaos ","title":"  Chaos\nMode "}`

	t.Run("created, input normalised", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		rec := serve(postGoalCreateHandler(store, quietLogger()), http.MethodPost, "/", body)
		got := decodeJSON[bitsgoals.CreateResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusCreated || got.Goal == nil || got.Goal.Title != "Chaos Mode" {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
		want := bitsgoals.CreateRequest{ChannelTwitchID: "9", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"}
		if len(store.created) != 1 || store.created[0] != want {
			t.Fatalf("store got %+v", store.created)
		}
	})

	t.Run("already active returns that goal", func(t *testing.T) {
		t.Parallel()
		active := bitsgoals.Goal{ID: 3, Title: "Old", Target: 500, Current: 250, Status: bitsgoals.StatusActive}
		store := &fakeGoalStore{createErr: fmt.Errorf("create: %w", bitsgoals.ErrActiveGoalExists), active: active, activeFound: true}
		rec := serve(postGoalCreateHandler(store, quietLogger()), http.MethodPost, "/", body)
		got := decodeJSON[bitsgoals.CreateResponse](t, rec)
		if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusExists || got.Goal == nil || got.Goal.Current != 250 {
			t.Fatalf("status %d body %s", rec.Code, rec.Body)
		}
	})

	t.Run("already active but gone or unreadable", func(t *testing.T) {
		t.Parallel()
		for name, store := range map[string]*fakeGoalStore{
			"gone":       {createErr: bitsgoals.ErrActiveGoalExists},
			"read error": {createErr: bitsgoals.ErrActiveGoalExists, activeErr: errors.New("pq: secret detail")},
		} {
			rec := serve(postGoalCreateHandler(store, quietLogger()), http.MethodPost, "/", body)
			got := decodeJSON[bitsgoals.CreateResponse](t, rec)
			if rec.Code != http.StatusOK || got.Status != bitsgoals.CreateStatusExists || got.Goal != nil || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body)
			}
		}
	})

	t.Run("bad input is 400 and never reaches the store", func(t *testing.T) {
		t.Parallel()
		store := &fakeGoalStore{}
		h := postGoalCreateHandler(store, quietLogger())
		for _, b := range []string{
			`not json`,
			`{"channel_twitch_id":"","target":500,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":0,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":1000000001,"effect_key":"chaos","title":"T"}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"two words","title":"T"}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"chaos","title":" "}`,
			`{"channel_twitch_id":"9","target":500,"effect_key":"chaos","title":"` + strings.Repeat("a", bitsgoals.MaxTitleLen+1) + `"}`,
		} {
			if rec := serve(h, http.MethodPost, "/", b); rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status %d body %s", b, rec.Code, rec.Body)
			}
		}
		if len(store.created) != 0 {
			t.Fatalf("store called for bad input: %+v", store.created)
		}
	})

	t.Run("store errors", func(t *testing.T) {
		t.Parallel()
		rec := serve(postGoalCreateHandler(&fakeGoalStore{createErr: fmt.Errorf("x: %w", bitsgoals.ErrInvalid)}, quietLogger()), http.MethodPost, "/", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("store ErrInvalid: status %d", rec.Code)
		}
		rec = serve(postGoalCreateHandler(&fakeGoalStore{createErr: errors.New("pq: secret detail")}, quietLogger()), http.MethodPost, "/", body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("store error: status %d body %s", rec.Code, rec.Body)
		}
	})
}

func TestGoalCancelHandler(t *testing.T) {
	t.Parallel()
	active := bitsgoals.Goal{ID: 3, Title: "Old", Target: 500, Current: 250, Status: bitsgoals.StatusActive}

	store := &fakeGoalStore{active: active}
	rec := serve(postGoalCancelHandler(store, quietLogger()), http.MethodPost, "/", `{"channel_twitch_id":"9"}`)
	got := decodeJSON[bitsgoals.CancelResponse](t, rec)
	if rec.Code != http.StatusOK || got.Status != bitsgoals.CancelStatusDone || got.Goal == nil || got.Goal.Status != bitsgoals.StatusCancelled {
		t.Fatalf("cancel: status %d body %s", rec.Code, rec.Body)
	}
	if len(store.cancelled) != 1 || store.cancelled[0] != "9" {
		t.Fatalf("cancelled = %v", store.cancelled)
	}

	rec = serve(postGoalCancelHandler(&fakeGoalStore{cancelErr: fmt.Errorf("c: %w", bitsgoals.ErrNoActiveGoal)}, quietLogger()), http.MethodPost, "/", `{"channel_twitch_id":"9"}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"none","goal":null}` {
		t.Fatalf("none: status %d body %s", rec.Code, rec.Body)
	}

	for _, b := range []string{`nope`, `{}`, `{"channel_twitch_id":"` + strings.Repeat("9", bitsgoals.MaxIDLen+1) + `"}`} {
		if rec := serve(postGoalCancelHandler(&fakeGoalStore{}, quietLogger()), http.MethodPost, "/", b); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d", b, rec.Code)
		}
	}

	rec = serve(postGoalCancelHandler(&fakeGoalStore{cancelErr: errors.New("pq: secret detail")}, quietLogger()), http.MethodPost, "/", `{"channel_twitch_id":"9"}`)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("error: status %d body %s", rec.Code, rec.Body)
	}
}

// TestGoalEndpointsRequireBotHMAC drives the real api.CoreAPIClient through
// the HMAC middleware for all three routes: signed calls work, unsigned ones
// are refused and never reach the store. Not parallel: it sets an env var.
func TestGoalEndpointsRequireBotHMAC(t *testing.T) {
	const envKey = "GOAL_TEST_BOT_API_HMAC_KEY"
	const keyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	t.Setenv(envKey, keyHex)

	active := bitsgoals.Goal{ID: 9, Title: "Chaos Mode", Target: 500, Current: 250, Status: bitsgoals.StatusActive}
	store := &fakeGoalStore{display: active, displayFound: true, active: active,
		top: []bitsgoals.Contributor{{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 5, Anonymous: true}}}
	hmac := nivekmiddleware.NewHMACMiddleware(envKey)
	e := echo.New()
	g := e.Group("/api")
	g.GET(apilib.GetBotGoal, getGoalStatusHandler(store, time.Now, quietLogger()), hmac)
	g.POST(apilib.PostBotGoalCreate, postGoalCreateHandler(store, quietLogger()), hmac)
	g.POST(apilib.PostBotGoalCancel, postGoalCancelHandler(store, quietLogger()), hmac)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	client, err := apilib.NewCoreAPIClient(srv.URL, keyHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := client.GoalStatus(ctx, "9")
	if err != nil || st.Goal == nil || st.Goal.ID != 9 || len(st.Top) != 1 || st.Top[0].DisplayName() != bitsgoals.AnonymousDisplayName {
		t.Fatalf("signed status = %+v, %v", st, err)
	}
	cr, err := client.GoalCreate(ctx, bitsgoals.CreateRequest{ChannelTwitchID: "9", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"})
	if err != nil || cr.Status != bitsgoals.CreateStatusCreated || cr.Goal == nil || cr.Goal.Title != "Chaos Mode" {
		t.Fatalf("signed create = %+v, %v", cr, err)
	}
	cc, err := client.GoalCancel(ctx, "9")
	if err != nil || cc.Status != bitsgoals.CancelStatusDone {
		t.Fatalf("signed cancel = %+v, %v", cc, err)
	}

	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, apilib.GetBotGoal + "?channel_twitch_id=9", ""},
		{http.MethodPost, apilib.PostBotGoalCreate, `{"channel_twitch_id":"9","target":5,"effect_key":"x","title":"y"}`},
		{http.MethodPost, apilib.PostBotGoalCancel, `{"channel_twitch_id":"9"}`},
	} {
		req, _ := http.NewRequest(r.method, srv.URL+"/api"+r.path, strings.NewReader(r.body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Fatalf("unsigned %s %s: status %d, want refused", r.method, r.path, resp.StatusCode)
		}
	}
	if len(store.created) != 1 || len(store.cancelled) != 1 {
		t.Fatalf("store calls: created %d cancelled %d, want 1 each (signed only)", len(store.created), len(store.cancelled))
	}
}

// TestGoalRoutesRegisteredWithBotAuth guards register.go: every !goal route
// must be bound with botAuth, never public.
func TestGoalRoutesRegisteredWithBotAuth(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		`e\.GET\(apilib\.GetBotGoal,`,
		`e\.POST\(apilib\.PostBotGoalCreate,`,
		`e\.POST\(apilib\.PostBotGoalCancel,`,
	} {
		re := regexp.MustCompile(`(?m)^\s*` + route + `.*, botAuth\)\s*$`)
		if !re.Match(src) {
			t.Errorf("register.go must register %s with botAuth", route)
		}
	}
}
