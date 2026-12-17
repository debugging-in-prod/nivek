package twitchbot

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

// broadcasterSays sends text as the channel's broadcaster ("9"/somechannel,
// no mod badge) and returns what the bot queued. The clock moves past the
// cooldown floor first.
func broadcasterSays(b *Bot, clk *fakeClock, id, text string) []string {
	clk.advance(cooldownFloor)
	b.handleWebhookMessage(chatEvent(id, "9", "somechannel", text, false))
	return drainSays(b)
}

func TestParseGoalAdd(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int64{
		"!goal add 100":        100,
		"!GOAL ADD 1":          1,
		"  !goal   add   250 ": 250,
		"!goal add 1000000000": bitsgoals.MaxManualAdd,
	} {
		if got, ok := parseGoalAdd(raw); !ok || got != want {
			t.Fatalf("%q: got %d %v, want %d", raw, got, ok, want)
		}
		if action, _ := parseGoalArgs(raw); action != goalActionAdd {
			t.Fatalf("%q: action %v, want add", raw, action)
		}
	}
	for _, raw := range []string{
		"!goal add",
		"!goal add 0",
		"!goal add -5",
		"!goal add +5",
		"!goal add abc",
		"!goal add 5e2",
		"!goal add 1,000",
		"!goal add 1.5",
		"!goal add 1000000001",
		"!goal add 99999999999999999999",
		"!goal add 100 extra",
		"!goal add 100 !fish",
	} {
		if got, ok := parseGoalAdd(raw); ok {
			t.Fatalf("%q: accepted as %d", raw, got)
		}
	}
	// "add" mid-line or as a create's bits is not the add subcommand.
	for _, raw := range []string{"hey !goal add 5", "!goal 500 add Add Party", "!goalx add 5"} {
		if isGoalAddCommand(raw) {
			t.Fatalf("%q: treated as !goal add", raw)
		}
	}
}

func TestGoalAddBroadcasterAllowed(t *testing.T) {
	t.Parallel()
	b, fake, fish, clk := goalBot(t)
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusAdded, Goal: activeGoal(350, 500)}

	got := broadcasterSays(b, clk, "msg-1", "!goal add 100")
	if len(got) != 1 || got[0] != "Test add +100: Chaos Mode 350/500 Bits (70%)." {
		t.Fatalf("replies = %q", got)
	}
	want := bitsgoals.AddRequest{ChannelTwitchID: "9", Bits: 100, MessageID: "msg-1"}
	if len(fake.adds) != 1 || fake.adds[0] != want || !fake.allDeadline {
		t.Fatalf("adds = %+v deadline %v", fake.adds, fake.allDeadline)
	}
	if fish.Load() != 0 {
		t.Fatal("!goal add must not dispatch other commands")
	}
}

func TestGoalAddUnlockReply(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	g := activeGoal(550, 500)
	g.Status = bitsgoals.StatusUnlocked
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusAdded, Goal: g, Unlocked: true}
	if got := broadcasterSays(b, clk, "msg-1", "!goal add 300"); len(got) != 1 || got[0] != "Test add +300: Chaos Mode unlocked (550/500 Bits)!" {
		t.Fatalf("replies = %q", got)
	}
}

func TestGoalAddModAndViewerAreSilent(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusAdded, Goal: activeGoal(350, 500)}
	for i, text := range []string{"!goal add 100", "!goal add", "!goal add abc", "!GOAL ADD 5"} {
		b.handleWebhookMessage(chatEvent(fmt.Sprint("mod", i), "50", "modguy", text, true))
		b.handleWebhookMessage(chatEvent(fmt.Sprint("viewer", i), "42", "viewer", text, false))
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("mod/viewer got replies: %q", got)
	}
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("mod/viewer reached core-api: %v", calls)
	}

	// The denied attempts didn't burn the cooldown: the broadcaster's add
	// right away still works (and other !goal subcommands still work for mods).
	b.handleWebhookMessage(chatEvent("b1", "9", "somechannel", "!goal add 100", false))
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("broadcaster blocked after denied attempts: %q", got)
	}
	fake.status = bitsgoals.StatusResponse{Goal: activeGoal(350, 500)}
	if got := modSays(b, clk, "m9", "!goal"); len(got) != 1 || got[0] != "Goal: Chaos Mode 350/500 Bits (70%)." {
		t.Fatalf("mod !goal = %q", got)
	}
}

// TestGoalAddHandlerRechecksBroadcaster: the handler itself is silent for a
// mod, whatever path reaches it.
func TestGoalAddHandlerRechecksBroadcaster(t *testing.T) {
	t.Parallel()
	b, fake, _, _ := goalBot(t)
	msg := &chatMessageEvent{BroadcasterUserId: "9", BroadcasterUserLogin: "somechannel", ChatterUserId: "50",
		ChatterUserLogin: "modguy", MessageId: "m1", Badges: []badges{{SetId: "moderator"}}}
	msg.Message.Text = "!goal add 100"
	b.handleGoalCommand(msg)
	if got := drainSays(b); len(got) != 0 || len(fake.callList()) != 0 {
		t.Fatalf("replies %q calls %v", got, fake.callList())
	}
}

func TestGoalAddNoActiveGoal(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusNone}
	if got := broadcasterSays(b, clk, "msg-1", "!goal add 100"); len(got) != 1 || got[0] != goalNoneReply {
		t.Fatalf("replies = %q", got)
	}
}

func TestGoalAddInvalidAmountRepliesUsage(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	for i, text := range []string{
		"!goal add",
		"!goal add 0",
		"!goal add -5",
		"!goal add abc",
		"!goal add 1000000001",
		"!goal add 100 extra",
	} {
		got := broadcasterSays(b, clk, fmt.Sprint("m", i), text)
		if len(got) != 1 || got[0] != goalAddUsage {
			t.Fatalf("%q: replies = %q", text, got)
		}
	}
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("invalid add reached core-api: %v", calls)
	}
	if goalAddUsage != "Usage: !goal add <bits> (test Bits for the active goal, 1-1000000000)" {
		t.Fatalf("usage = %q", goalAddUsage)
	}
	if utf8.RuneCountInString(goalAddUsage) > maxChatReplyLen || sanitizeChatReply(goalAddUsage) != goalAddUsage {
		t.Fatalf("usage line not chat-safe: %q", goalAddUsage)
	}
}

func TestGoalAddSilentCases(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)

	fake.addErr = errors.New("core-api down")
	if got := broadcasterSays(b, clk, "m1", "!goal add 5"); len(got) != 0 {
		t.Fatalf("error: %q", got)
	}
	fake.addErr = nil
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusDuplicate, Goal: activeGoal(5, 500)}
	if got := broadcasterSays(b, clk, "m2", "!goal add 5"); len(got) != 0 {
		t.Fatalf("duplicate: %q", got)
	}
	fake.add = bitsgoals.AddResponse{Status: "weird"}
	if got := broadcasterSays(b, clk, "m3", "!goal add 5"); len(got) != 0 {
		t.Fatalf("unknown status: %q", got)
	}
	// A redelivery after the goal unlocked or was cancelled: core-api says
	// "duplicate" with the ended goal, and the bot must not answer with the
	// no-goal line (or anything else).
	for i, status := range []string{bitsgoals.StatusUnlocked, bitsgoals.StatusCancelled} {
		g := activeGoal(500, 500)
		g.Status = status
		fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusDuplicate, Goal: g}
		if got := broadcasterSays(b, clk, fmt.Sprint("m", 4+i), "!goal add 5"); len(got) != 0 {
			t.Fatalf("duplicate after %s: %q", status, got)
		}
	}
	if calls := fake.callList(); len(calls) != 5 {
		t.Fatalf("calls = %v", calls)
	}
}

// TestGoalAddOneReplyPerCooldown: a burst of adds inside the cooldown floor
// gets one reply and one core-api call.
func TestGoalAddOneReplyPerCooldown(t *testing.T) {
	t.Parallel()
	b, fake, _, _ := goalBot(t)
	fake.add = bitsgoals.AddResponse{Status: bitsgoals.AddStatusAdded, Goal: activeGoal(5, 500)}
	for i := range 3 {
		b.handleWebhookMessage(chatEvent(fmt.Sprint("m", i), "9", "somechannel", "!goal add 5", false))
	}
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("replies = %q", got)
	}
	if calls := fake.callList(); len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestBuildGoalAddReplyIsChatSafe(t *testing.T) {
	t.Parallel()
	g := activeGoal(bitsgoals.MaxTarget-1, bitsgoals.MaxTarget)
	g.Title = strings.Repeat("ž", bitsgoals.MaxTitleLen)
	for _, res := range []bitsgoals.AddResponse{
		{Status: bitsgoals.AddStatusAdded, Goal: g},
		{Status: bitsgoals.AddStatusAdded, Goal: g, Unlocked: true},
		{Status: bitsgoals.AddStatusAdded},
	} {
		got := buildGoalAddReply(res, bitsgoals.MaxManualAdd)
		if got == "" || utf8.RuneCountInString(got) > maxChatReplyLen || sanitizeChatReply(got) != got {
			t.Fatalf("reply not chat-safe: %q", got)
		}
	}
	if got := buildGoalAddReply(bitsgoals.AddResponse{Status: bitsgoals.AddStatusDuplicate}, 5); got != "" {
		t.Fatalf("duplicate reply = %q", got)
	}
}
