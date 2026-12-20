package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// fakeConnectRelay serves one device, a fixed backlog and a fixed goal.
type fakeConnectRelay struct {
	backlog  []overlayrelay.Event
	goal     bitsgoals.Goal
	found    bool
	goalErr  error
	goalUser int
	goalNow  time.Time
	// twitchID, twitchLogin and twitchErr answer BroadcasterIdentity.
	twitchID    string
	twitchLogin string
	twitchErr   error
	// onReplay, when set, runs once inside the first EventsAfter call, so a
	// test can push to the outbox while replay is in progress.
	onReplay     func()
	onReplayOnce sync.Once
}

func (f *fakeConnectRelay) BroadcasterIdentity(int) (overlayrelay.BroadcasterIdentity, error) {
	if f.twitchErr != nil {
		return overlayrelay.BroadcasterIdentity{}, f.twitchErr
	}
	return overlayrelay.BroadcasterIdentity{UserID: f.twitchID, UserLogin: f.twitchLogin}, nil
}

func (f *fakeConnectRelay) AuthenticateDevice(token string) (*overlayrelay.Device, error) {
	if token != "good" {
		return nil, overlayrelay.ErrDeviceNotFound
	}
	return &overlayrelay.Device{Id: 3, UserId: 7}, nil
}

func (f *fakeConnectRelay) EventsAfter(_ int, since int64, _ int) ([]overlayrelay.Event, error) {
	if f.onReplay != nil {
		f.onReplayOnce.Do(f.onReplay)
	}
	var out []overlayrelay.Event
	for _, e := range f.backlog {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeConnectRelay) CurrentGoal(userID int, now time.Time) (bitsgoals.Goal, bool, error) {
	f.goalUser, f.goalNow = userID, now
	return f.goal, f.found, f.goalErr
}

var connectTestNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestGoalStateFrame(t *testing.T) {
	active := bitsgoals.Goal{ID: 9, Title: "Confetti", Target: 1000, Current: 250, Status: bitsgoals.StatusActive, EffectKey: "confetti"}
	unlockedAt := connectTestNow.Add(-2 * time.Minute)
	recent := bitsgoals.Goal{ID: 8, Title: "Old", Target: 100, Current: 120, Status: bitsgoals.StatusUnlocked, UnlockedAt: &unlockedAt}

	for name, tc := range map[string]struct {
		relay  *fakeConnectRelay
		ok     bool
		wantID int64
	}{
		"active":            {&fakeConnectRelay{goal: active, found: true}, true, 9},
		"recently unlocked": {&fakeConnectRelay{goal: recent, found: true}, true, 8},
		"none":              {&fakeConnectRelay{}, false, 0},
		"load failure":      {&fakeConnectRelay{goalErr: errors.New("db down")}, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			frame, ok := goalStateFrame(quietLogger(), tc.relay, 7, connectTestNow)
			if ok != tc.ok || tc.relay.goalUser != 7 || !tc.relay.goalNow.Equal(connectTestNow) {
				t.Fatalf("ok=%v user=%d now=%v", ok, tc.relay.goalUser, tc.relay.goalNow)
			}
			if !ok {
				return
			}
			if frame.Type != overlayrelay.MsgEvent || frame.Event == nil || frame.Event.Seq != 0 || frame.Event.Kind != overlayrelay.KindGoal {
				t.Fatalf("frame = %+v", frame)
			}
			var p overlayrelay.GoalPayload
			if err := json.Unmarshal(frame.Event.Payload, &p); err != nil || p.ID != tc.wantID {
				t.Fatalf("payload = %+v (%v)", p, err)
			}
		})
	}
}

// dialConnect starts the connect handler and completes a hello.
func dialConnect(t *testing.T, relay *fakeConnectRelay, since int64) (*websocket.Conn, context.Context) {
	t.Helper()
	return dialConnectEnabled(t, relay, nil, since)
}

// dialConnectEnabled is dialConnect with a subscription tracker.
func dialConnectEnabled(t *testing.T, relay *fakeConnectRelay, enabled *overlayrelay.EnabledSubscriptions, since int64) (*websocket.Conn, context.Context) {
	t.Helper()
	return dialConnectWith(t, relay, overlayrelay.NewRegistry(), enabled, since)
}

// dialConnectWith is dialConnectEnabled over a given registry, so a test can
// push to the connection (and wire enabled.OnChange to it).
func dialConnectWith(t *testing.T, relay *fakeConnectRelay, registry *overlayrelay.Registry, enabled *overlayrelay.EnabledSubscriptions, since int64) (*websocket.Conn, context.Context) {
	t.Helper()
	e := echo.New()
	e.GET("/connect", connectHandler(quietLogger(), relay, registry, enabled, func() time.Time { return connectTestNow }))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/connect", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	hello, _ := json.Marshal(overlayrelay.Hello{Type: overlayrelay.MsgHello, Token: "good", Since: since})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	return conn, ctx
}

// readFrames reads frames until n arrived or nothing comes for wait.
func readFrames(t *testing.T, ctx context.Context, conn *websocket.Conn, n int, wait time.Duration) []overlayrelay.ServerFrame {
	t.Helper()
	var out []overlayrelay.ServerFrame
	for len(out) < n {
		rctx, cancel := context.WithTimeout(ctx, wait)
		_, raw, err := conn.Read(rctx)
		cancel()
		if err != nil {
			break
		}
		var f overlayrelay.ServerFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("bad frame %s: %v", raw, err)
		}
		out = append(out, f)
	}
	return out
}

// readRaw reads one frame and returns its JSON exactly as sent.
func readRaw(t *testing.T, ctx context.Context, conn *websocket.Conn) string {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, raw, err := conn.Read(rctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(raw)
}

func frameSummary(frames []overlayrelay.ServerFrame) string {
	var parts []string
	for _, f := range frames {
		if f.Event != nil {
			parts = append(parts, f.Type+":"+string(f.Event.Kind))
		} else {
			parts = append(parts, f.Type)
		}
	}
	return strings.Join(parts, ",")
}

func TestConnectSendsGoalStateAfterReady(t *testing.T) {
	backlog := []overlayrelay.Event{{Seq: 1, TwitchMessageId: "m1", Kind: overlayrelay.KindCheer, Payload: json.RawMessage(`{}`)}}
	active := bitsgoals.Goal{ID: 9, Title: "Confetti", Target: 1000, Current: 250, Status: bitsgoals.StatusActive, EffectKey: "confetti"}

	t.Run("goal: hello, backlog, ready, then the unsequenced goal frame", func(t *testing.T) {
		conn, ctx := dialConnect(t, &fakeConnectRelay{backlog: backlog, goal: active, found: true}, 0)
		frames := readFrames(t, ctx, conn, 3, 2*time.Second)
		if got := frameSummary(frames); got != "event:cheer,ready,event:goal" {
			t.Fatalf("frames = %s", got)
		}
		state := frames[2].Event
		if state.Seq != 0 || !strings.HasPrefix(state.TwitchMessageId, overlayrelay.GoalStateMessageIDPrefix) {
			t.Fatalf("state frame = %+v", state)
		}
		var p overlayrelay.GoalPayload
		if err := json.Unmarshal(state.Payload, &p); err != nil || p.Current != 250 || p.Target != 1000 || p.Status != "active" {
			t.Fatalf("state payload = %+v (%v)", p, err)
		}
	})

	for name, relay := range map[string]*fakeConnectRelay{
		"no goal":      {backlog: backlog},
		"load failure": {backlog: backlog, goalErr: errors.New("db down")},
	} {
		t.Run(name+": nothing extra, connection stays up", func(t *testing.T) {
			conn, ctx := dialConnect(t, relay, 0)
			frames := readFrames(t, ctx, conn, 2, 2*time.Second)
			if got := frameSummary(frames); got != "event:cheer,ready" {
				t.Fatalf("frames = %s", got)
			}
			// Still serving, and nothing was queued after ready: the very next
			// frame is the answer to a ping. (A timed-out read would close a
			// coder/websocket conn, so probe with a ping instead of waiting.)
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
				t.Fatal(err)
			}
			if got := frameSummary(readFrames(t, ctx, conn, 1, 2*time.Second)); got != "pong" {
				t.Fatalf("after ping got %q, want pong", got)
			}
		})
	}
}
