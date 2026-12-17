package twitchbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

// fakeGoalAPI implements the three !goal calls. Any other CoreAPIClient
// method panics via the nil embedded interface.
type fakeGoalAPI struct {
	api.CoreAPIClient
	mu sync.Mutex

	status    bitsgoals.StatusResponse
	statusErr error
	create    bitsgoals.CreateResponse
	createErr error
	cancel    bitsgoals.CancelResponse
	cancelErr error
	add       bitsgoals.AddResponse
	addErr    error
	adds      []bitsgoals.AddRequest

	calls       []string // "status:<ch>", "create:<ch>", "cancel:<ch>", "add:<ch>"
	creates     []bitsgoals.CreateRequest
	allDeadline bool
}

func (f *fakeGoalAPI) record(ctx context.Context, call string) {
	_, ok := ctx.Deadline()
	if len(f.calls) == 0 {
		f.allDeadline = ok
	} else {
		f.allDeadline = f.allDeadline && ok
	}
	f.calls = append(f.calls, call)
}

func (f *fakeGoalAPI) GoalStatus(ctx context.Context, ch string) (bitsgoals.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "status:"+ch)
	return f.status, f.statusErr
}

func (f *fakeGoalAPI) GoalCreate(ctx context.Context, req bitsgoals.CreateRequest) (bitsgoals.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "create:"+req.ChannelTwitchID)
	f.creates = append(f.creates, req)
	return f.create, f.createErr
}

func (f *fakeGoalAPI) GoalCancel(ctx context.Context, ch string) (bitsgoals.CancelResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "cancel:"+ch)
	return f.cancel, f.cancelErr
}

func (f *fakeGoalAPI) GoalAdd(ctx context.Context, req bitsgoals.AddRequest) (bitsgoals.AddResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "add:"+req.ChannelTwitchID)
	f.adds = append(f.adds, req)
	return f.add, f.addErr
}

func (f *fakeGoalAPI) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// goalCooldownSecs mirrors the seed row in init.sql / prod-apply-goal-command.sql.
const goalCooldownSecs = 5

func goalBot(t *testing.T) (*Bot, *fakeGoalAPI, *atomic.Int32, *fakeClock) {
	t.Helper()
	var fish atomic.Int32
	b, clk := dispatchBot(&fish)
	fake := &fakeGoalAPI{}
	b.coreAPI = fake
	b.addTestCommand(goalTrigger, builtinRegistry["goal"], goalCooldownSecs)
	return b, fake, &fish, clk
}

// modSays sends text as a mod ("50"/modguy) and returns what the bot queued.
// The clock moves past the cooldown floor first, so consecutive calls are
// never throttled (the floor is the only window a mod is held to).
func modSays(b *Bot, clk *fakeClock, id, text string) []string {
	clk.advance(cooldownFloor)
	b.handleWebhookMessage(chatEvent(id, "50", "modguy", text, true))
	return drainSays(b)
}

func activeGoal(current, target int64) *bitsgoals.Goal {
	return &bitsgoals.Goal{ID: 9, ChannelTwitchID: "9", Title: "Chaos Mode", Target: target, Current: current,
		EffectKey: "chaos", Status: bitsgoals.StatusActive}
}

func TestGoalRegistered(t *testing.T) {
	t.Parallel()
	if _, ok := builtinRegistry["goal"]; !ok {
		t.Fatal(`builtinRegistry is missing "goal"; its seed row would stay inactive`)
	}
}

func TestParseGoalArgs(t *testing.T) {
	t.Parallel()
	create := func(target int64, key, title string) bitsgoals.CreateRequest {
		return bitsgoals.CreateRequest{Target: target, EffectKey: key, Title: title}
	}
	cases := []struct {
		raw    string
		action goalAction
		req    bitsgoals.CreateRequest
	}{
		{"!goal", goalActionStatus, bitsgoals.CreateRequest{}},
		{"!GOAL   ", goalActionStatus, bitsgoals.CreateRequest{}},
		{"hey !goal 500 chaos Chaos Mode", goalActionStatus, bitsgoals.CreateRequest{}}, // mid-line: status only
		{"!goal cancel", goalActionCancel, bitsgoals.CreateRequest{}},
		{"!goal CANCEL ", goalActionCancel, bitsgoals.CreateRequest{}},
		{"!goal cancel now", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 chaos Chaos Mode", goalActionCreate, create(500, "chaos", "Chaos Mode")},
		{"!goal  500   CHAOS_mode-2   Chaos   Mode  ", goalActionCreate, create(500, "chaos_mode-2", "Chaos Mode")},
		{"!goal 500 chaos Title with !fish inside", goalActionCreate, create(500, "chaos", "Title with !fish inside")},
		{"!goal 1000000000 x T", goalActionCreate, create(bitsgoals.MaxTarget, "x", "T")},
		{"!goal 500 cancel Cancel Party", goalActionCreate, create(500, "cancel", "Cancel Party")},
		{"!goal 500", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 chaos", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal chaos 500 Title", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 0 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal -5 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal +5 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 1,000 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 5e2 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 1000000001 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 99999999999999999999 chaos T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 cha!os T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 " + strings.Repeat("k", bitsgoals.MaxEffectKeyLen+1) + " T", goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 chaos " + strings.Repeat("t", bitsgoals.MaxTitleLen+1), goalActionUsage, bitsgoals.CreateRequest{}},
		{"!goal 500 chaos " + strings.Repeat("é", bitsgoals.MaxTitleLen), goalActionCreate, create(500, "chaos", strings.Repeat("é", bitsgoals.MaxTitleLen))},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			action, req := parseGoalArgs(tc.raw)
			if action != tc.action || req != tc.req {
				t.Fatalf("got %v %+v, want %v %+v", action, req, tc.action, tc.req)
			}
		})
	}
}

func TestBuildGoalStatusReply(t *testing.T) {
	t.Parallel()
	named := func(login string, bits int64) bitsgoals.Contributor {
		return bitsgoals.Contributor{ChatterTwitchID: "id-" + login, ChatterLogin: login, Bits: bits}
	}
	anon := bitsgoals.Contributor{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 90, Anonymous: true}
	unlocked := activeGoal(520, 500)
	unlocked.Status = bitsgoals.StatusUnlocked
	cancelled := activeGoal(10, 500)
	cancelled.Status = bitsgoals.StatusCancelled

	cases := []struct {
		name string
		st   bitsgoals.StatusResponse
		want string
	}{
		{"active with top", bitsgoals.StatusResponse{Goal: activeGoal(250, 500), Top: []bitsgoals.Contributor{named("alice", 120), named("bob", 80)}},
			"Goal: Chaos Mode 250/500 Bits (50%). Top: alice 120, bob 80"},
		{"anonymous labelled", bitsgoals.StatusResponse{Goal: activeGoal(290, 500), Top: []bitsgoals.Contributor{named("alice", 120), anon, named("bob", 80)}},
			"Goal: Chaos Mode 290/500 Bits (58%). Top: alice 120, Anonymous 90, bob 80"},
		{"anonymous by id only", bitsgoals.StatusResponse{Goal: activeGoal(90, 500), Top: []bitsgoals.Contributor{{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 90}}},
			"Goal: Chaos Mode 90/500 Bits (18%). Top: Anonymous 90"},
		{"at most three", bitsgoals.StatusResponse{Goal: activeGoal(10, 500), Top: []bitsgoals.Contributor{named("a", 4), named("b", 3), named("c", 2), named("d", 1)}},
			"Goal: Chaos Mode 10/500 Bits (2%). Top: a 4, b 3, c 2"},
		{"no contributors", bitsgoals.StatusResponse{Goal: activeGoal(0, 500), Top: []bitsgoals.Contributor{}},
			"Goal: Chaos Mode 0/500 Bits (0%)."},
		{"percent rounds down", bitsgoals.StatusResponse{Goal: activeGoal(499, 500)}, "Goal: Chaos Mode 499/500 Bits (99%)."},
		{"blank login is not invented", bitsgoals.StatusResponse{Goal: activeGoal(5, 500), Top: []bitsgoals.Contributor{named("", 5)}},
			"Goal: Chaos Mode 5/500 Bits (1%). Top: ? 5"},
		{"recent unlock", bitsgoals.StatusResponse{Goal: unlocked}, "Goal unlocked: Chaos Mode (520/500)"},
		{"none", bitsgoals.StatusResponse{}, goalNoneReply},
		{"cancelled is none", bitsgoals.StatusResponse{Goal: cancelled}, goalNoneReply},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := buildGoalStatusReply(tc.st); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
	if goalNoneReply != "No Bits goal is active. Set one: !goal <bits> <effect> <title>" {
		t.Fatalf("none reply changed: %q", goalNoneReply)
	}
}

// TestGoalStatusReplyWorstCaseFits: the longest valid title, largest numbers
// and longest names stay one sanitiser-stable line under the cap.
func TestGoalStatusReplyWorstCaseFits(t *testing.T) {
	t.Parallel()
	g := activeGoal(bitsgoals.MaxTarget-1, bitsgoals.MaxTarget)
	g.Title = strings.Repeat("ž", bitsgoals.MaxTitleLen)
	st := bitsgoals.StatusResponse{Goal: g}
	for i := range bitsgoals.ChatTopContributors {
		st.Top = append(st.Top, bitsgoals.Contributor{ChatterTwitchID: fmt.Sprint(i), ChatterLogin: strings.Repeat("w", bitsgoals.MaxLoginLen), Bits: bitsgoals.MaxBits})
	}
	got := buildGoalStatusReply(st)
	if n := utf8.RuneCountInString(got); n > maxChatReplyLen {
		t.Fatalf("reply is %d runes: %q", n, got)
	}
	if sanitizeChatReply(got) != got {
		t.Fatalf("reply changed by the sanitiser: %q", got)
	}
}

func TestGoalStatusFromChat(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.status = bitsgoals.StatusResponse{Goal: activeGoal(250, 500), Top: []bitsgoals.Contributor{
		{ChatterTwitchID: "1", ChatterLogin: "alice", Bits: 120},
		{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 50, Anonymous: true},
		{ChatterTwitchID: "2", ChatterLogin: "bob", Bits: 80},
	}}
	got := modSays(b, clk, "m1", "!goal")
	if len(got) != 1 || got[0] != "Goal: Chaos Mode 250/500 Bits (50%). Top: alice 120, Anonymous 50, bob 80" {
		t.Fatalf("replies = %q", got)
	}
	if calls := fake.callList(); len(calls) != 1 || calls[0] != "status:9" || !fake.allDeadline {
		t.Fatalf("calls = %v, deadline %v", calls, fake.allDeadline)
	}

	fake.status = bitsgoals.StatusResponse{}
	if got := modSays(b, clk, "m2", "!goal"); len(got) != 1 || got[0] != goalNoneReply {
		t.Fatalf("none = %q", got)
	}
	unlocked := activeGoal(510, 500)
	unlocked.Status = bitsgoals.StatusUnlocked
	fake.status = bitsgoals.StatusResponse{Goal: unlocked}
	if got := modSays(b, clk, "m3", "!goal"); len(got) != 1 || got[0] != "Goal unlocked: Chaos Mode (510/500)" {
		t.Fatalf("unlocked = %q", got)
	}
}

func TestGoalCreateFromChat(t *testing.T) {
	t.Parallel()
	b, fake, fish, clk := goalBot(t)
	fake.create = bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusCreated, Goal: activeGoal(0, 500)}

	got := modSays(b, clk, "m1", "!goal 500 Chaos Chaos Mode !fish")
	if len(got) != 1 || got[0] != "Goal set: Chaos Mode, 500 Bits." {
		t.Fatalf("replies = %q", got)
	}
	want := bitsgoals.CreateRequest{ChannelTwitchID: "9", Target: 500, EffectKey: "chaos", Title: "Chaos Mode !fish"}
	if len(fake.creates) != 1 || fake.creates[0] != want || !fake.allDeadline {
		t.Fatalf("creates = %+v", fake.creates)
	}
	if fish.Load() != 0 {
		t.Fatal("words in the goal title must not dispatch other commands")
	}

	// Already active: show its progress.
	fake.create = bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusExists, Goal: activeGoal(250, 500)}
	if got := modSays(b, clk, "m2", "!goal 100 x Another"); len(got) != 1 || got[0] != "A goal is already active (250/500). !goal cancel first." {
		t.Fatalf("exists = %q", got)
	}
	fake.create = bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusExists}
	if got := modSays(b, clk, "m3", "!goal 100 x Another"); len(got) != 1 || got[0] != "A goal is already active. !goal cancel first." {
		t.Fatalf("exists without goal = %q", got)
	}
}

func TestGoalCancelFromChat(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.cancel = bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusDone, Goal: activeGoal(10, 500)}
	if got := modSays(b, clk, "m1", "!goal cancel"); len(got) != 1 || got[0] != "Goal cancelled." {
		t.Fatalf("cancel = %q", got)
	}
	fake.cancel = bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusNone}
	if got := modSays(b, clk, "m2", "!goal cancel"); len(got) != 1 || got[0] != "No active goal." {
		t.Fatalf("none = %q", got)
	}
	if calls := fake.callList(); len(calls) != 2 || calls[0] != "cancel:9" || calls[1] != "cancel:9" {
		t.Fatalf("calls = %v", calls)
	}
}

func TestGoalBadSyntaxRepliesUsage(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	for i, text := range []string{
		"!goal 500",
		"!goal 500 chaos",
		"!goal abc chaos Title",
		"!goal 0 chaos Title",
		"!goal 1000000001 chaos Title",
		"!goal 500 cha!os Title",
		"!goal cancel please",
		"!goal 500 chaos " + strings.Repeat("t", bitsgoals.MaxTitleLen+1),
	} {
		got := modSays(b, clk, fmt.Sprint("m", i), text)
		if len(got) != 1 || got[0] != goalUsage {
			t.Fatalf("%q: replies = %q", text, got)
		}
	}
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("malformed !goal reached core-api: %v", calls)
	}
	if utf8.RuneCountInString(goalUsage) > maxChatReplyLen || sanitizeChatReply(goalUsage) != goalUsage {
		t.Fatalf("usage line not chat-safe: %q", goalUsage)
	}
}

func TestGoalNonModIsSilent(t *testing.T) {
	t.Parallel()
	b, fake, fish, _ := goalBot(t)
	fake.status = bitsgoals.StatusResponse{Goal: activeGoal(1, 500)}
	for i, text := range []string{
		"!goal",
		"!goal 500 chaos Chaos !fish",
		"!goal cancel",
		"!goal 500", // bad syntax: still no usage reply for a non-mod
		"hey !goal", // mid-line
	} {
		b.handleWebhookMessage(chatEvent(fmt.Sprint("m", i), "42", "viewer", text, false))
	}
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("non-mod reached core-api: %v", calls)
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("non-mod got replies: %q", got)
	}
	if fish.Load() != 0 {
		t.Fatal("a non-mod !goal title must not dispatch other commands")
	}

	// The non-mod attempts didn't burn the cooldown: a mod right away works.
	b.handleWebhookMessage(chatEvent("m9", "50", "modguy", "!goal", true))
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("mod blocked after non-mod attempts: %q", got)
	}
}

func TestGoalBroadcasterAllowedWithoutModBadge(t *testing.T) {
	t.Parallel()
	b, fake, _, _ := goalBot(t)
	fake.cancel = bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusNone}
	b.handleWebhookMessage(chatEvent("m1", "9", "somechannel", "!goal cancel", false))
	if got := drainSays(b); len(got) != 1 || got[0] != "No active goal." {
		t.Fatalf("broadcaster replies = %q", got)
	}
}

// TestGoalMidLineIsStatusForMods: a !goal later in a line goes through the
// word scan, so it can only ever show the status (never create or cancel).
func TestGoalMidLineIsStatusForMods(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	got := modSays(b, clk, "m1", "hey !goal cancel")
	if len(got) != 1 || got[0] != goalNoneReply {
		t.Fatalf("replies = %q", got)
	}
	if calls := fake.callList(); len(calls) != 1 || calls[0] != "status:9" {
		t.Fatalf("calls = %v", calls)
	}
}

func TestGoalCoreAPIErrorIsSilent(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	boom := errors.New("core-api down")
	fake.statusErr, fake.createErr, fake.cancelErr = boom, boom, boom
	for i, text := range []string{"!goal", "!goal 500 chaos Chaos Mode", "!goal cancel"} {
		if got := modSays(b, clk, fmt.Sprint("m", i), text); len(got) != 0 {
			t.Fatalf("%q: error must be silent, got %q", text, got)
		}
	}
	if calls := fake.callList(); len(calls) != 3 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestGoalUnknownResponseIsSilent(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.create = bitsgoals.CreateResponse{Status: "weird"}
	fake.cancel = bitsgoals.CancelResponse{Status: ""}
	if got := modSays(b, clk, "m1", "!goal 500 chaos Chaos Mode"); len(got) != 0 {
		t.Fatalf("create = %q", got)
	}
	if got := modSays(b, clk, "m2", "!goal cancel"); len(got) != 0 {
		t.Fatalf("cancel = %q", got)
	}
}

// TestGoalCooldown: mods skip the row's windows but are held to the
// cooldown floor, so a burst of !goal gets one reply; after the floor it
// answers again. Every path (status, create, cancel) shares the one gate.
func TestGoalCooldown(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	fake.cancel = bitsgoals.CancelResponse{Status: bitsgoals.CancelStatusNone}
	b.handleWebhookMessage(chatEvent("m1", "50", "modguy", "!goal", true))
	b.handleWebhookMessage(chatEvent("m2", "51", "othermod", "!goal cancel", true))
	b.handleWebhookMessage(chatEvent("m3", "9", "somechannel", "!goal 500 x T", false))
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("replies inside the floor = %q, want 1", got)
	}
	if calls := fake.callList(); len(calls) != 1 {
		t.Fatalf("calls inside the floor = %v", calls)
	}

	clk.advance(cooldownFloor - time.Millisecond)
	b.handleWebhookMessage(chatEvent("m4", "51", "othermod", "!goal cancel", true))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied before the floor ended: %q", got)
	}
	clk.advance(time.Millisecond)
	b.handleWebhookMessage(chatEvent("m5", "51", "othermod", "!goal cancel", true))
	if got := drainSays(b); len(got) != 1 || got[0] != "No active goal." {
		t.Fatalf("after the floor = %q", got)
	}
}

func TestGoalIgnoresSelfAndNoReplyLogins(t *testing.T) {
	t.Parallel()
	b, fake, _, _ := goalBot(t)
	b.handleWebhookMessage(chatEvent("m1", "1", "peanutbudderbot", "!goal", true))
	b.handleWebhookMessage(chatEvent("m2", "88", "nightbot", "!goal cancel", true))
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("core-api called for bot/no-reply chatters: %v", calls)
	}
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied to bot/no-reply chatters: %q", got)
	}
}

func TestGoalInactiveWithoutSeedRow(t *testing.T) {
	t.Parallel()
	var fish atomic.Int32
	b, _ := dispatchBot(&fish)
	fake := &fakeGoalAPI{}
	b.coreAPI = fake
	b.handleWebhookMessage(chatEvent("m1", "50", "modguy", "!goal 500 chaos Chaos !fish", true))
	if calls := fake.callList(); len(calls) != 0 {
		t.Fatalf("handler ran without a seed row: %v", calls)
	}
	// Without the row the message is ordinary chat: other triggers still work.
	if fish.Load() != 1 {
		t.Fatalf("fish calls = %d, want 1", fish.Load())
	}
}

// TestGoalReplyIsSanitised: whatever core-api returns (a hostile or oversized
// title), the posted line is one line, capped, and not a chat command.
func TestGoalReplyIsSanitised(t *testing.T) {
	t.Parallel()
	b, fake, _, clk := goalBot(t)
	g := activeGoal(1, 500)
	g.Title = "x\n/ban y " + strings.Repeat("z", 600)
	fake.status = bitsgoals.StatusResponse{Goal: g}
	fake.create = bitsgoals.CreateResponse{Status: bitsgoals.CreateStatusCreated, Goal: g}
	for i, text := range []string{"!goal", "!goal 500 chaos T"} {
		got := modSays(b, clk, fmt.Sprint("m", i), text)
		if len(got) != 1 {
			t.Fatalf("%q: replies = %q", text, got)
		}
		r := got[0]
		if strings.ContainsAny(r, "\n\r") || utf8.RuneCountInString(r) > maxChatReplyLen ||
			strings.HasPrefix(r, "/") || strings.HasPrefix(r, ".") {
			t.Fatalf("%q: reply not sanitised: %q", text, r)
		}
	}
}
