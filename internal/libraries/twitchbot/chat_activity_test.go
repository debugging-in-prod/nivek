package twitchbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// activityRig drives a tracker on a fake clock that starts on a bucket edge.
// Pushes complete at once with the rig's delivered/err.
type activityRig struct {
	t         *testing.T
	tr        *chatActivityTracker
	clk       *fakeClock
	live      bool
	delivered bool
	err       error
	n         int
}

func newActivityRig(t *testing.T) *activityRig {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	tr := newChatActivityTracker()
	tr.now = clk.now
	return &activityRig{t: t, tr: tr, clk: clk, live: true, delivered: true}
}

// chat records n messages, each from a new chatter.
func (r *activityRig) chat(n int) {
	for range n {
		r.n++
		r.tr.record("somechannel", "9", fmt.Sprint("u", r.n))
	}
}

func (r *activityRig) tick() []overlayrelay.ActivityRequest {
	r.t.Helper()
	var out []overlayrelay.ActivityRequest
	for _, p := range r.tr.tick(func(string) bool { return r.live }) {
		if err := overlayrelay.ValidateActivityRequest(p.req); err != nil {
			r.t.Fatalf("core-api would refuse %+v: %v", p.req, err)
		}
		out = append(out, p.req)
		r.tr.done(p, r.delivered, r.err)
	}
	return out
}

// run ticks for d, calling each (if set) before every tick, and returns the
// pushes.
func (r *activityRig) run(d time.Duration, each func()) []overlayrelay.ActivityRequest {
	r.t.Helper()
	var out []overlayrelay.ActivityRequest
	for end := r.clk.now().Add(d); r.clk.now().Before(end); {
		r.clk.advance(activityTickInterval)
		if each != nil {
			each()
		}
		out = append(out, r.tick()...)
	}
	return out
}

// keepHot tops the window up so the level stays at 1.
func (r *activityRig) keepHot() {
	if n := r.total(); n < overlayrelay.DefaultActivityTarget {
		r.chat(overlayrelay.DefaultActivityTarget - n)
	}
}

func (r *activityRig) total() int {
	a := r.tr.channels["somechannel"]
	if a == nil {
		return 0
	}
	total, _ := a.count(r.clk.now(), "")
	return total
}

func triggers(pushes []overlayrelay.ActivityRequest) int {
	n := 0
	for _, p := range pushes {
		if p.Triggered {
			n++
		}
	}
	return n
}

func TestChatActivityWindowExpiry(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(3)
	r.clk.advance(25 * time.Second)
	r.chat(2)
	for _, step := range []struct {
		advance time.Duration
		want    int
	}{
		{0, 5},
		{34 * time.Second, 5}, // t=59s: the first bucket's last second
		{time.Second, 2},      // t=60s
		{19 * time.Second, 2}, // t=79s
		{time.Second, 0},      // t=80s
	} {
		r.clk.advance(step.advance)
		if got := r.total(); got != step.want {
			t.Fatalf("after %s more: %d messages, want %d", step.advance, got, step.want)
		}
	}
	// A reused ring slot starts over.
	r.chat(1)
	if got := r.total(); got != 1 {
		t.Fatalf("after reuse: %d messages, want 1", got)
	}
}

func TestChatActivityLevel(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]float64{1: 0.05, 8: 0.4, 20: 1, 50: 1} {
		r := newActivityRig(t)
		r.chat(n)
		got := r.tick()
		if len(got) != 1 || got[0].Level != want || got[0].MsgsPerMin != float64(n) ||
			got[0].Target != 20 || !got[0].Live || got[0].ChannelTwitchID != "9" {
			t.Errorf("%d messages: pushed %+v, want level %v", n, got, want)
		}
	}
}

func TestChatActivityChatterCap(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	say := func(chatter string) { r.tr.record("SomeChannel", "9", chatter) }
	say("spammer")
	r.clk.advance(30 * time.Second)
	for range 10 {
		say("spammer")
	}
	if got := r.total(); got != 3 {
		t.Fatalf("one chatter counted %d times, want 3", got)
	}
	say("alice")
	if got := r.total(); got != 4 {
		t.Fatalf("total %d, want 4: the cap is per chatter", got)
	}
	// The first message leaves the window: room for exactly one more.
	r.clk.advance(30 * time.Second)
	say("spammer")
	say("spammer")
	if got := r.total(); got != 4 {
		t.Fatalf("total %d, want 4 (3 spammer, 1 alice)", got)
	}
}

func TestChatActivityWindowIsBounded(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(overlayrelay.MaxActivityMsgsPerMin + 50)
	if got := r.total(); got != overlayrelay.MaxActivityMsgsPerMin {
		t.Fatalf("counted %d", got)
	}
	r.tick() // still a request core-api accepts
}

func TestChatActivityFilters(t *testing.T) {
	t.Parallel()
	b, _ := dispatchBot(&atomic.Int32{})
	b.chatActivity = newChatActivityTracker()
	b.live = map[string]bool{"somechannel": true, "offline": false}
	count := func() int {
		a := b.chatActivity.channels["somechannel"]
		if a == nil {
			return 0
		}
		total, _ := a.count(time.Now(), "")
		return total
	}

	foreign := `{"broadcaster_user_login":"somechannel","broadcaster_user_id":"9","source_broadcaster_user_id":"10",` +
		`"chatter_user_id":"42","chatter_user_login":"alice","message_id":"f1","message":{"text":"hi"}}`
	b.handleWebhookMessage(&EventSubSubscriptionResponse{Event: []byte(foreign)})
	b.handleWebhookMessage(chatEvent("self", "1", "peanutbudderbot", "hi", false))
	b.handleWebhookMessage(chatEvent("bot", "77", "nightbot", "hi", false))
	b.handleWebhookMessage(chatEventIn("10", "offline", "o1", "42", "alice", "hi", false))
	b.handleWebhookMessage(chatEventIn("11", "unknown", "o2", "42", "alice", "hi", false))
	if len(b.chatActivity.channels) != 0 {
		t.Fatalf("filtered messages were counted: %v", b.chatActivity.channels)
	}

	b.seenChatIDs = newMessageIDCache(16)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "hello", false))
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "hello", false)) // Twitch retry
	if got := count(); got != 1 {
		t.Fatalf("counted %d, want 1", got)
	}

	// "!" commands count, whatever then handles them.
	for i, text := range []string{"!fish", "!hi", "!newpromo 60 x", "!b 20", "!nuke", "!notacommand"} {
		b.handleWebhookMessage(chatEvent(fmt.Sprint("c", i), fmt.Sprint(100+i), fmt.Sprint("user", i), text, false))
	}
	if got := count(); got != 7 {
		t.Fatalf("counted %d, want 7", got)
	}
}

func TestChatActivityTriggersAfterHold(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(20)
	if got := r.tick(); triggers(got) != 0 {
		t.Fatalf("triggered at once: %+v", got)
	}
	r.clk.advance(activityTriggerHold - time.Millisecond)
	if got := r.tick(); triggers(got) != 0 {
		t.Fatalf("triggered before the hold: %+v", got)
	}
	r.clk.advance(time.Millisecond)
	got := r.tick()
	if len(got) != 1 || !got[0].Triggered || !got[0].Cooldown || got[0].Level != 1 || got[0].MsgsPerMin != 20 {
		t.Fatalf("at the hold: %+v", got)
	}
}

func TestChatActivityHoldRestartsWhenLevelDips(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(20)
	r.clk.advance(59 * time.Second)
	r.tick() // hold starts
	r.clk.advance(time.Second)
	r.tick() // the window emptied
	r.chat(20)
	r.clk.advance(time.Second)
	r.tick() // hold starts again
	r.clk.advance(activityTriggerHold - time.Millisecond)
	if got := r.tick(); triggers(got) != 0 {
		t.Fatalf("the interrupted hold counted: %+v", got)
	}
	r.clk.advance(time.Millisecond)
	if got := r.tick(); triggers(got) != 1 {
		t.Fatalf("no trigger after a full hold: %+v", got)
	}
}

func TestChatActivityCooldownOnly(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(20)
	r.tick()
	r.clk.advance(activityTriggerHold)
	if got := r.tick(); triggers(got) != 1 {
		t.Fatalf("no trigger: %+v", got)
	}
	firedAt := r.clk.now()

	// Busy through the cooldown: the level is still sent, never as 0, and
	// nothing triggers.
	r.chat(5)
	got := r.run(activityCooldown-activityTickInterval, r.keepHot)
	if len(got) < 15 {
		t.Fatalf("only %d frames during the cooldown", len(got))
	}
	for i, p := range got {
		if p.Triggered || !p.Cooldown || p.Level != 1 || p.MsgsPerMin < 20 {
			t.Fatalf("frame %d during the cooldown: %+v", i, p)
		}
	}
	if got[0].MsgsPerMin != 25 {
		t.Fatalf("window was reset: %+v", got[0])
	}

	// Still busy when it ends: it takes a fresh hold to trigger again, once.
	for triggers(r.run(activityTickInterval, r.keepHot)) == 0 {
		if r.clk.now().Sub(firedAt) > activityCooldown+time.Minute {
			t.Fatal("never re-armed")
		}
	}
	if took := r.clk.now().Sub(firedAt); took != activityCooldown+activityTriggerHold {
		t.Fatalf("second trigger after %s, want %s", took, activityCooldown+activityTriggerHold)
	}
	if n := triggers(r.run(time.Minute, r.keepHot)); n != 0 {
		t.Fatalf("%d triggers inside the second cooldown", n)
	}
}

func TestChatActivityLevelFallsDuringCooldown(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(20)
	r.tick()
	r.clk.advance(activityTriggerHold)
	r.tick()
	r.clk.advance(30 * time.Second)
	r.chat(8)
	r.tick()
	r.clk.advance(30 * time.Second) // the first 20 expire
	got := r.tick()
	if len(got) != 1 || got[0].Level != 0.4 || got[0].MsgsPerMin != 8 || !got[0].Cooldown {
		t.Fatalf("pushed %+v", got)
	}
	// Quiet at the end of the cooldown: nothing fires, and the flag clears.
	last := r.run(activityCooldown, nil)
	if triggers(last) != 0 || last[len(last)-1].Cooldown {
		t.Fatalf("after the cooldown: %+v", last[len(last)-1])
	}
}

func TestChatActivityOfflineClears(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(30)
	r.tick() // hold starts
	r.live = false
	r.clk.advance(activityTriggerHold - time.Millisecond)
	if got := r.tick(); len(got) != 0 {
		t.Fatalf("pushed inside the minimum interval: %+v", got)
	}
	r.clk.advance(time.Millisecond)
	got := r.tick()
	want := overlayrelay.ActivityRequest{ChannelTwitchID: "9", ActivityPayload: overlayrelay.ActivityPayload{Target: 20}}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("pushed %+v, want %+v", got, want)
	}
	if len(r.tr.channels) != 0 {
		t.Fatal("offline channel kept in memory")
	}
	if got := r.run(time.Minute, nil); len(got) != 0 {
		t.Fatalf("offline channel still pushed: %+v", got)
	}

	// The next stream starts from nothing.
	r.live = true
	r.chat(1)
	if got := r.tick(); len(got) != 1 || got[0].MsgsPerMin != 1 || got[0].Cooldown {
		t.Fatalf("next stream: %+v", got)
	}
}

func TestChatActivityThrottle(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.tr.target = 100 // one message is a 0.01 change
	expect := func(step string, want ...float64) {
		t.Helper()
		got := r.tick()
		if len(got) != len(want) || (len(want) == 1 && got[0].MsgsPerMin != want[0]) {
			t.Fatalf("%s: pushed %+v, want %v", step, got, want)
		}
	}
	r.chat(10)
	expect("first", 10)
	r.chat(10)
	r.clk.advance(activityPushMinInterval - time.Millisecond)
	expect("inside 2s")
	r.clk.advance(time.Millisecond)
	expect("at 2s", 20)
	r.chat(1)
	r.clk.advance(activityPushMinInterval)
	expect("change of 0.01")
	r.chat(1)
	expect("change of 0.02", 22)
	r.clk.advance(activityHeartbeat - time.Millisecond)
	expect("no change")
	r.clk.advance(time.Millisecond)
	expect("heartbeat", 22)
}

func TestChatActivityTriggerSkipsThrottle(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	r.chat(20)
	r.tick() // hold starts
	r.clk.advance(1900 * time.Millisecond)
	a := r.tr.channels["somechannel"]
	a.lastPush = r.clk.now() // as if a push had just gone out
	r.clk.advance(100 * time.Millisecond)
	if got := r.tick(); triggers(got) != 1 {
		t.Fatalf("trigger waited for the throttle: %+v", got)
	}
	r.chat(5)
	r.clk.advance(activityPushMinInterval - time.Millisecond)
	if got := r.tick(); len(got) != 0 {
		t.Fatalf("ordinary push right after a trigger: %+v", got)
	}
}

func TestChatActivitySkipsUndelivered(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]error{"no overlay": nil, "core-api down": errors.New("down")} {
		t.Run(name, func(t *testing.T) {
			r := newActivityRig(t)
			r.delivered, r.err = false, fail
			r.chat(1)
			r.tick()
			// The level moves on every tick, but nothing goes out before the probe.
			if got := r.run(activityHeartbeat-activityTickInterval, func() { r.chat(1) }); len(got) != 0 {
				t.Fatalf("pushed %+v with nobody listening", got)
			}

			// An overlay connects: the next probe finds it, then changes flow again.
			r.delivered, r.err = true, nil
			if got := r.run(activityTickInterval, nil); len(got) != 1 || got[0].MsgsPerMin != 20 {
				t.Fatalf("probe = %+v", got)
			}
			r.clk.advance(50 * time.Second) // the window empties
			r.tick()
			r.chat(3)
			if got := r.run(activityPushMinInterval, nil); len(got) != 1 || got[0].MsgsPerMin != 3 {
				t.Fatalf("after reconnect = %+v", got)
			}
		})
	}
}

func TestChatActivityOnePushInFlight(t *testing.T) {
	t.Parallel()
	r := newActivityRig(t)
	isLive := func(string) bool { return true }
	r.chat(20)
	first := r.tr.tick(isLive)
	r.clk.advance(activityTriggerHold)
	if got := r.tr.tick(isLive); len(first) != 1 || len(got) != 0 {
		t.Fatalf("first %+v, while in flight %+v", first, got)
	}
	// The trigger that came up meanwhile goes out once the push is done, once.
	r.tr.done(first[0], true, nil)
	if got := r.tick(); triggers(got) != 1 {
		t.Fatalf("held trigger = %+v", got)
	}
	if n := triggers(r.run(5*time.Second, nil)); n != 0 {
		t.Fatalf("trigger sent %d more times", n)
	}
}

// From a chat message to the signed request, through the real client.
func TestChatActivityReachesCoreAPI(t *testing.T) {
	t.Parallel()
	type call struct {
		path string
		req  overlayrelay.ActivityRequest
	}
	calls := make(chan call, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{path: r.URL.Path}
		_ = json.NewDecoder(r.Body).Decode(&c.req)
		calls <- c
		_, _ = w.Write([]byte(`{"delivered":true}`))
	}))
	t.Cleanup(srv.Close)
	client, err := api.NewCoreAPIClient(srv.URL, strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := dispatchBot(&atomic.Int32{})
	b.coreAPI, b.chatActivity, b.live = client, newChatActivityTracker(), map[string]bool{}
	b.setLive("SomeChannel", true)
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "a private joke", false))

	pushes := b.chatActivity.tick(b.knownLive)
	if len(pushes) != 1 {
		t.Fatalf("pushes = %+v", pushes)
	}
	b.pushChatActivity(context.Background(), pushes[0])
	got := <-calls
	if got.path != "/api/bot/overlay/activity" || got.req != pushes[0].req || got.req.MsgsPerMin != 1 {
		t.Fatalf("sent %+v", got)
	}
	if a := b.chatActivity.channels["somechannel"]; !a.delivered || a.inFlight {
		t.Fatalf("state after the push = %+v", a)
	}

	// A panicking client is recovered and frees the channel.
	b.coreAPI = nil
	pushes[0].channel.inFlight = true
	b.pushChatActivity(context.Background(), pushes[0])
	if a := b.chatActivity.channels["somechannel"]; a.delivered || a.inFlight || !a.failing {
		t.Fatalf("state after a panic = %+v", a)
	}
}
