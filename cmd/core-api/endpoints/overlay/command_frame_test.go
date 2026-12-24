package overlay

import (
	"strings"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const nukeFrame = `{"type":"command","command":"nuke","args":[],"user_id":"42","user_login":"alice","user_name":"alice","user_color":"","is_mod":false,"is_broadcaster":false,"ts":"2026-12-10T12:00:00Z"}`

func pushNuke(r *overlayrelay.Registry) bool {
	return r.PushEphemeral("111", overlayrelay.CommandFrame(overlayrelay.CommandRequest{
		ChannelTwitchID: "111", Command: "nuke", UserID: "42", UserLogin: "alice",
	}, connectTestNow))
}

func cheerEvent(seq int64) overlayrelay.Event {
	return overlayrelay.Event{UserId: 7, Seq: seq, TwitchMessageId: "m", Kind: overlayrelay.KindCheer, Payload: []byte(`{"bits":1}`)}
}

// A command between two durable events reaches a connected overlay in order
// and leaves the durable sequence as it was: 411, then 412. After a reconnect
// from the saved cursor the durable event is replayed and the command isn't.
func TestCommandFrameIsLiveOnlyAndLeavesSeqAlone(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	relay := &fakeConnectRelay{twitchID: "111", backlog: []overlayrelay.Event{cheerEvent(411)}}
	conn, ctx := dialConnectWith(t, relay, registry, nil, 410)
	if got := readRaw(t, ctx, conn); !strings.Contains(got, `"seq":411`) {
		t.Fatalf("backlog = %s", got)
	}
	readRaw(t, ctx, conn) // ready

	if !pushNuke(registry) {
		t.Fatal("not delivered to a connected overlay")
	}
	next := cheerEvent(412)
	registry.Push(7, overlayrelay.ServerFrame{Type: overlayrelay.MsgEvent, Event: &next})

	if got := readRaw(t, ctx, conn); got != nukeFrame {
		t.Fatalf("frame = %s\nwant    %s", got, nukeFrame)
	}
	if got := readRaw(t, ctx, conn); !strings.Contains(got, `"seq":412`) {
		t.Fatalf("durable event after the command = %s", got)
	}

	again := &fakeConnectRelay{twitchID: "111", backlog: []overlayrelay.Event{cheerEvent(411), next}}
	conn2, ctx2 := dialConnectWith(t, again, registry, nil, 411)
	if got := readRaw(t, ctx2, conn2); !strings.Contains(got, `"seq":412`) {
		t.Fatalf("replay = %s", got)
	}
	if got := readRaw(t, ctx2, conn2); !strings.HasPrefix(got, `{"type":"ready"`) {
		t.Fatalf("after replay = %s, want ready", got)
	}
	expectNoFrame(t, ctx2, conn2, 200*time.Millisecond)
}

// A command sent while the overlay is still replaying is held until ready, so
// it never lands inside the backlog.
func TestCommandDuringReplayArrivesAfterReady(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	relay := &fakeConnectRelay{twitchID: "111", backlog: []overlayrelay.Event{cheerEvent(1), cheerEvent(2)}}
	relay.onReplay = func() { pushNuke(registry) }
	conn, ctx := dialConnectWith(t, relay, registry, nil, 0)

	for i, want := range []string{`"seq":1`, `"seq":2`, `"type":"ready"`, nukeFrame} {
		if got := readRaw(t, ctx, conn); !strings.Contains(got, want) {
			t.Fatalf("frame %d = %s, want %s", i, got, want)
		}
	}
}
