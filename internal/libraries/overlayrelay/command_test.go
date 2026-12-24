package overlayrelay

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func validCommand() CommandRequest {
	return CommandRequest{
		ChannelTwitchID: "111", Command: "b", Args: []string{"20"},
		UserID: "42", UserLogin: "alice", UserName: "Alice", UserColor: "#FF7F50", IsMod: true,
	}
}

var commandAt = time.Date(2026, 12, 24, 13, 0, 0, 0, time.FixedZone("CET", 3600))

// The exact JSON is the contract in docs/OVERLAY_RELAY.md.
func TestCommandFrameWireContract(t *testing.T) {
	t.Parallel()
	bare := CommandRequest{ChannelTwitchID: "111", Command: "nuke", UserID: "111", UserLogin: "streamer", IsBroadcaster: true}
	for name, tc := range map[string]struct {
		req  CommandRequest
		want string
	}{
		"full": {validCommand(), `{"type":"command","command":"b","args":["20"],"user_id":"42","user_login":"alice","user_name":"Alice","user_color":"#FF7F50","is_mod":true,"is_broadcaster":false,"ts":"2026-12-24T12:00:00Z"}`},
		"bare": {bare, `{"type":"command","command":"nuke","args":[],"user_id":"111","user_login":"streamer","user_name":"streamer","user_color":"","is_mod":false,"is_broadcaster":true,"ts":"2026-12-24T12:00:00Z"}`},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(CommandFrame(tc.req, commandAt))
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("frame = %s\nwant    %s", raw, tc.want)
			}
		})
	}
}

// Other frame types must not gain any command field.
func TestOtherFramesCarryNoCommandFields(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(ServerFrame{Type: MsgPong})
	if err != nil || string(raw) != `{"type":"pong"}` {
		t.Fatalf("pong = %s, %v", raw, err)
	}
}

func TestValidateCommandRequest(t *testing.T) {
	t.Parallel()
	if err := ValidateCommandRequest(validCommand()); err != nil {
		t.Fatalf("valid request refused: %v", err)
	}
	for name, breakIt := range map[string]func(*CommandRequest){
		"no channel":       func(r *CommandRequest) { r.ChannelTwitchID = " " },
		"long channel":     func(r *CommandRequest) { r.ChannelTwitchID = strings.Repeat("1", maxCommandIDLen+1) },
		"no command":       func(r *CommandRequest) { r.Command = "" },
		"raw trigger":      func(r *CommandRequest) { r.Command = "!b" },
		"mixed case":       func(r *CommandRequest) { r.Command = "zeroG" },
		"chat as command":  func(r *CommandRequest) { r.Command = "hello chat" },
		"too many args":    func(r *CommandRequest) { r.Args = make([]string, MaxCommandArgs+1) },
		"long arg":         func(r *CommandRequest) { r.Args = []string{strings.Repeat("x", MaxCommandArgLen+1)} },
		"no user id":       func(r *CommandRequest) { r.UserID = "" },
		"long user id":     func(r *CommandRequest) { r.UserID = strings.Repeat("1", maxCommandIDLen+1) },
		"no user login":    func(r *CommandRequest) { r.UserLogin = "" },
		"long user login":  func(r *CommandRequest) { r.UserLogin = strings.Repeat("x", maxCommandUserLen+1) },
		"long user name":   func(r *CommandRequest) { r.UserName = strings.Repeat("x", maxCommandUserLen+1) },
		"malformed colour": func(r *CommandRequest) { r.UserColor = "red" },
	} {
		t.Run(name, func(t *testing.T) {
			req := validCommand()
			breakIt(&req)
			if err := ValidateCommandRequest(req); !errors.Is(err, ErrInvalidCommand) {
				t.Fatalf("err = %v, want ErrInvalidCommand", err)
			}
		})
	}
}

func TestPushEphemeralReachesOnlyThatBroadcaster(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	mine := r.AddBroadcaster(7, 1, "111", func() {})
	other := r.AddBroadcaster(8, 2, "222", func() {})

	if !r.PushEphemeral("111", CommandFrame(validCommand(), commandAt)) {
		t.Fatal("connected overlay: want delivered")
	}
	if len(mine.Out()) != 1 || len(other.Out()) != 0 {
		t.Fatalf("queued mine=%d other=%d, want 1 and 0", len(mine.Out()), len(other.Out()))
	}
	if frame := <-mine.Out(); frame.Type != MsgCommand || frame.Event != nil {
		t.Fatalf("frame = %+v, want a command with no event (so no seq)", frame)
	}
}

func TestPushEphemeralWithNoOverlayIsDropped(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	unknown := r.AddBroadcaster(9, 3, "", func() {}) // identity lookup failed at connect
	gone := r.AddBroadcaster(7, 1, "111", func() {})
	r.Remove(gone)

	for _, id := range []string{"111", "333", ""} {
		if r.PushEphemeral(id, CommandFrame(validCommand(), commandAt)) {
			t.Errorf("PushEphemeral(%q) = delivered with no overlay", id)
		}
	}
	if (*Registry)(nil).PushEphemeral("111", ServerFrame{Type: MsgCommand}) {
		t.Error("nil registry delivered")
	}
	if len(unknown.Out()) != 0 {
		t.Error("frame reached an overlay whose broadcaster is unknown")
	}
	// Nothing is kept for the next connection.
	if again := r.AddBroadcaster(7, 1, "111", func() {}); len(again.Out()) != 0 {
		t.Error("a dropped command was held for the reconnect")
	}
}

// A full outbox drops the command but must not cut the socket paid events use.
func TestPushEphemeralFullOutboxKeepsConnection(t *testing.T) {
	t.Parallel()
	closed := false
	r := NewRegistry()
	conn := r.AddBroadcaster(7, 1, "111", func() { closed = true })
	for i := range outboxDepth {
		if !r.PushEphemeral("111", CommandFrame(validCommand(), commandAt)) {
			t.Fatalf("push %d dropped early", i)
		}
	}
	if r.PushEphemeral("111", CommandFrame(validCommand(), commandAt)) {
		t.Fatal("push into a full outbox reported delivered")
	}
	if closed || len(conn.Out()) != outboxDepth {
		t.Fatalf("closed=%v queued=%d", closed, len(conn.Out()))
	}
}
