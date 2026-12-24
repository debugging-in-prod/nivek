package twitchbot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/commands"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// relayServer is a core-api that records every request the bot makes.
type relayServer struct {
	mu       sync.Mutex
	paths    []string
	commands []overlayrelay.CommandRequest
	status   int
}

func (s *relayServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, r.URL.Path)
	var req overlayrelay.CommandRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.commands = append(s.commands, req)
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	_, _ = w.Write([]byte(`{"delivered":true}`))
}

// take returns the commands received since the last take.
func (s *relayServer) take() []overlayrelay.CommandRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.commands
	s.commands = nil
	return out
}

func (s *relayServer) names() []string {
	var out []string
	for _, c := range s.take() {
		out = append(out, c.Command)
	}
	return out
}

// overlayBot is dispatchBot talking to a relayServer through the real client.
func overlayBot(t *testing.T) (*Bot, *relayServer, *fakeClock, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	b, clk := dispatchBot(calls)
	relay := &relayServer{}
	srv := httptest.NewServer(relay)
	t.Cleanup(srv.Close)
	client, err := api.NewCoreAPIClient(srv.URL, strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	b.coreAPI = client
	return b, relay, clk, calls
}

func TestNonCommandChatMakesNoRelayCall(t *testing.T) {
	t.Parallel()
	b, relay, clk, _ := overlayBot(t)
	for i, text := range []string{
		"hello chat",
		"b",
		"nuke it",
		"please !nuke the beans", // not the first word
		"!",
		"!!nuke",
		"!nukes",
		"!notacommand",
		"!hi",   // the channel's custom command: the bot answers it
		"!fish", // a bot command with no overlay action
		"kiwi dawdle wb!",
		"",
	} {
		b.handleWebhookMessage(chatEvent(fmt.Sprint("m", i), "42", "alice", text, false))
		clk.advance(defaultPerUserCooldown)
	}
	// Ignored senders, even with a real command.
	b.handleWebhookMessage(chatEvent("self", "1", "peanutbudderbot", "!nuke", false))
	b.handleWebhookMessage(chatEvent("bot", "77", "nightbot", "!nuke", false))

	if len(relay.paths) != 0 {
		t.Fatalf("non-command chat reached core-api: %v", relay.paths)
	}
}

func TestOverlayCommandIsPushed(t *testing.T) {
	t.Parallel()
	b, relay, _, _ := overlayBot(t)
	ev := `{"broadcaster_user_login":"somechannel","broadcaster_user_id":"9","chatter_user_id":"42",` +
		`"chatter_user_login":"alice","chatter_user_name":"Alice","message_id":"m1","color":"#FF7F50",` +
		`"badges":[{"set_id":"moderator","id":"1","info":""}],"message":{"text":"!B  Vex !fish some more chat"}}`
	b.handleWebhookMessage(&EventSubSubscriptionResponse{Event: []byte(ev)})
	b.handleWebhookMessage(&EventSubSubscriptionResponse{Event: []byte(ev)}) // Twitch retry

	want := []overlayrelay.CommandRequest{{
		ChannelTwitchID: "9", Command: "b", Args: []string{"Vex"},
		UserID: "42", UserLogin: "alice", UserName: "Alice", UserColor: "#FF7F50", IsMod: true,
	}}
	if got := relay.take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pushed %+v\nwant   %+v", got, want)
	}
	if !slices.Equal(relay.paths, []string{"/api/bot/overlay/command"}) {
		t.Fatalf("paths = %v", relay.paths)
	}
	if says := drainSays(b); len(says) != 0 {
		t.Fatalf("overlay commands must be silent in chat, said %q", says)
	}
}

func TestOverlayCommandBroadcasterFlags(t *testing.T) {
	t.Parallel()
	b, relay, _, _ := overlayBot(t)
	b.handleWebhookMessage(chatEvent("m1", "9", "somechannel", "!nuke", false))
	got := relay.take()
	if len(got) != 1 || !got[0].IsBroadcaster || got[0].IsMod || got[0].Args == nil {
		t.Fatalf("pushed %+v", got)
	}
}

func TestOverlayCommandArgs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		max  int
		want []string
	}{
		{"!b", 1, []string{}},
		{"!b 20", 1, []string{"20"}},
		{"!b   20  extra", 1, []string{"20"}},
		{"!nuke now please", 0, []string{}},
		{"!b \u034f", 1, []string{}}, // chat clients append invisible runes
	} {
		if got := overlayCommandArgs(tc.text, tc.max); !slices.Equal(got, tc.want) {
			t.Errorf("overlayCommandArgs(%q, %d) = %q, want %q", tc.text, tc.max, got, tc.want)
		}
	}
}

func TestOverlayCommandCooldowns(t *testing.T) {
	t.Parallel()
	b, relay, clk, _ := overlayBot(t)
	n := 0
	send := func(chatter, text string, mod bool) []string {
		n++
		b.handleWebhookMessage(chatEvent(fmt.Sprint("m", n), chatter, "user"+chatter, text, mod))
		return relay.names()
	}
	expect := func(step string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: pushed %v, want %v", step, got, want)
		}
	}

	expect("first use", send("42", "!g 3", false), "g")
	expect("global window, through an alias", send("43", "!grenade", false))
	expect("another command", send("43", "!nuke", false), "nuke")
	clk.advance(defaultGlobalCooldown)
	expect("per-user window", send("42", "!g", false))
	expect("someone else after the global window", send("43", "!grenade", false), "g")
	expect("mods keep the floor", send("50", "!g", true))
	clk.advance(cooldownFloor)
	expect("mods skip the windows", send("50", "!g", true), "g")
}

func TestOverlayCommandRefusalsBurnNoCooldown(t *testing.T) {
	t.Parallel()
	b, fake, _ := activityBot(&atomic.Int32{})
	message := func(chatter string) *chatMessageEvent {
		return &chatMessageEvent{BroadcasterUserId: "9", BroadcasterUserLogin: "somechannel",
			ChatterUserId: chatter, ChatterUserLogin: "user" + chatter, Message: chatMessageBody{Text: "!x"}}
	}
	allowed := func(chatter string, cmd overlayCommand) bool {
		_, ok := b.evaluateOverlayCommand(message(chatter), cmd)
		return ok
	}

	// Role.
	modOnly := overlayCommand{trigger: "!modonly", minRole: "mod"}
	if allowed("42", modOnly) {
		t.Fatal("a viewer ran a mod command")
	}
	if !allowed("9", modOnly) {
		t.Fatal("the broadcaster was refused, or the viewer's attempt took the cooldown")
	}

	// Channel switch. "!fish" stands in for an overlay command that has one.
	switched := overlayCommand{trigger: "!fish", minRole: "everyone"}
	fake.states["9"] = activity.States{activity.Fishing: false}
	if allowed("42", switched) {
		t.Fatal("ran while switched off")
	}
	b.activities.put("9", activity.States{activity.Fishing: true})
	if !allowed("42", switched) {
		t.Fatal("still refused once on, or the paused attempt took the cooldown")
	}

	// Oversized argument.
	long := message("42")
	long.Message.Text = "!b " + strings.Repeat("x", overlayrelay.MaxCommandArgLen+1)
	if _, ok := b.evaluateOverlayCommand(long, overlayCommands["!b"]); ok {
		t.Fatal("oversized argument allowed")
	}
	if !allowed("42", overlayCommands["!b"]) {
		t.Fatal("the oversized attempt took the cooldown")
	}
}

// A trigger the bot or the streamer already uses is theirs, not the overlay's.
func TestOverlayCommandGivesWayToExistingCommands(t *testing.T) {
	t.Parallel()
	b, relay, clk, calls := overlayBot(t)
	b.customCommands["somechannel"]["!discord"] = commands.Commands{Trigger: "!discord", ResponseTmpl: ptr("our invite"), MinRole: "everyone"}
	b.addTestCommand("!quack", func(*Bot, *chatMessageEvent) { calls.Add(1) }, 0)

	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!discord", false))
	b.handleWebhookMessage(chatEvent("m2", "42", "alice", "!quack", false))
	if got := relay.names(); len(got) != 0 {
		t.Fatalf("pushed %v", got)
	}
	if says := drainSays(b); !slices.Equal(says, []string{"our invite"}) || calls.Load() != 1 {
		t.Fatalf("says = %q, builtin calls = %d", says, calls.Load())
	}

	// In a channel without that custom command it is the overlay's.
	clk.advance(defaultPerUserCooldown)
	b.handleWebhookMessage(chatEventIn("10", "otherchannel", "m3", "42", "alice", "!discord", false))
	if got := relay.names(); !slices.Equal(got, []string{"discord"}) {
		t.Fatalf("pushed %v", got)
	}
}

func TestOverlayCommandFailureIsSilentAndNotRetried(t *testing.T) {
	t.Parallel()
	b, relay, _, _ := overlayBot(t)
	relay.status = http.StatusInternalServerError
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!nuke", false))
	if len(relay.paths) != 1 || len(drainSays(b)) != 0 {
		t.Fatalf("calls = %v", relay.paths)
	}

	b.coreAPI = nil
	b.handleWebhookMessage(chatEvent("m2", "43", "bob", "!shake", false)) // must not panic
}

// The recognised set, its aliases and the documented table must agree, and
// every request the bot can build must pass core-api's validation.
func TestOverlayCommandTable(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../../docs/OVERLAY_RELAY.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\| (`!.*?`) \\|").FindAllStringSubmatch(string(doc), -1) {
		for _, trigger := range regexp.MustCompile("`(![^`]+)`").FindAllStringSubmatch(row[2], -1) {
			documented[trigger[1]] = row[1]
		}
	}
	got := map[string]string{}
	for trigger, cmd := range overlayCommands {
		got[trigger] = cmd.name()
		if commands.IsReservedTrigger(trigger) || trigger != strings.ToLower(trigger) {
			t.Errorf("%s can never match", trigger)
		}
		if err := overlayrelay.ValidateCommandRequest(overlayrelay.CommandRequest{
			ChannelTwitchID: "9", Command: cmd.name(), Args: make([]string, cmd.maxArgs), UserID: "42", UserLogin: "alice",
		}); err != nil {
			t.Errorf("%s: core-api would refuse it: %v", trigger, err)
		}
	}
	if !reflect.DeepEqual(got, documented) {
		t.Errorf("overlayCommands = %v\ndocumented      = %v", got, documented)
	}
}
