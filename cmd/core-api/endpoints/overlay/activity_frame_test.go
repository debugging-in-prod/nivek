package overlay

import (
	"strings"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const activityFrame = `{"type":"chat_activity","level":0.4,"msgs_per_min":8,"target":20,"triggered":false,"cooldown":false,"live":true,"ts":"2026-12-10T12:00:00Z"}`

// A chat_activity frame reaches the connected overlay between durable events
// without a seq, and is not replayed: neither one sent with no overlay
// connected nor one the overlay already got.
func TestActivityFrameIsLiveOnly(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	push := func() bool {
		return registry.PushEphemeral("111", overlayrelay.ActivityFrame(overlayrelay.ActivityRequest{
			ChannelTwitchID: "111",
			ActivityPayload: overlayrelay.ActivityPayload{Level: 0.4, MsgsPerMin: 8, Target: 20, Live: true},
		}, connectTestNow))
	}
	if push() {
		t.Fatal("delivered with no overlay connected")
	}

	conn, ctx := dialConnectWith(t, &fakeConnectRelay{twitchID: "111"}, registry, nil, 411)
	if got := readRaw(t, ctx, conn); !strings.HasPrefix(got, `{"type":"ready"`) {
		t.Fatalf("first frame = %s, want ready", got)
	}
	if !push() {
		t.Fatal("not delivered to a connected overlay")
	}
	next := cheerEvent(412)
	registry.Push(7, overlayrelay.ServerFrame{Type: overlayrelay.MsgEvent, Event: &next})
	if got := readRaw(t, ctx, conn); got != activityFrame {
		t.Fatalf("frame = %s\nwant    %s", got, activityFrame)
	}
	if got := readRaw(t, ctx, conn); !strings.Contains(got, `"seq":412`) {
		t.Fatalf("durable event after it = %s", got)
	}

	conn2, ctx2 := dialConnectWith(t, &fakeConnectRelay{twitchID: "111"}, registry, nil, 412)
	readRaw(t, ctx2, conn2) // ready
	expectNoFrame(t, ctx2, conn2, 200*time.Millisecond)
}
