package twitchbot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
)

// fakeActivityAPI serves the switches plus the few calls AutoShout and !stalk
// make. Any other method panics via the nil embedded interface.
type fakeActivityAPI struct {
	api.CoreAPIClient
	states  map[string]activity.States
	err     error
	lookups int
	bounded bool // the last lookup had a deadline
}

func (f *fakeActivityAPI) GetChannelActivities(ctx context.Context, ch string) (activity.States, error) {
	f.lookups++
	_, f.bounded = ctx.Deadline()
	return f.states[ch], f.err
}

func (f *fakeActivityAPI) IncrementAutoShoutCount(int, string) error              { return nil }
func (f *fakeActivityAPI) SetStalkLastMessage(channel, target, text string) error { return nil }

// activityBot is dispatchBot with live switches and a counting handler behind
// each switchable trigger.
func activityBot(calls *atomic.Int32) (*Bot, *fakeActivityAPI, *fakeClock) {
	b, clk := dispatchBot(calls)
	fake := &fakeActivityAPI{states: map[string]activity.States{}}
	b.coreAPI = fake
	b.activities = newActivityCache()
	b.activities.now = clk.now
	count := func(*Bot, *chatMessageEvent) { calls.Add(1) }
	b.addTestCommand("!dad", count, 0)
	b.addTestCommand("!bread", count, 0)
	return b, fake, clk
}

func TestCommandsRespectTheirSwitch(t *testing.T) {
	t.Parallel()
	for trigger, key := range map[string]activity.Key{"!fish": activity.Fishing, "!dad": activity.Dad} {
		t.Run(trigger, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			b, fake, clk := activityBot(&calls)
			n := 0
			send := func(channelID, text string) {
				n++
				b.handleWebhookMessage(chatEventIn(channelID, "chan"+channelID, fmt.Sprint(n), "42", "alice", text, false))
			}

			send("9", trigger)
			if calls.Load() != 1 {
				t.Fatal("must run by default (nothing saved)")
			}

			fake.states["9"] = activity.States{key: false}
			clk.advance(activityCacheTTL)
			send("9", trigger)
			if calls.Load() != 1 {
				t.Fatal("ran while switched off")
			}
			send("9", "!bread")
			send("10", trigger)
			if calls.Load() != 3 {
				t.Fatal("the switch leaked to another command or channel")
			}

			// The paused attempt burned no cooldown: back on, it runs at once.
			fake.states["9"] = activity.States{key: true}
			b.activities.put("9", fake.states["9"])
			send("9", trigger)
			if calls.Load() != 4 {
				t.Fatal("did not resume, or the paused use took the cooldown")
			}
		})
	}
}

func TestPausedStalkIsSilentAndKeepsItsTarget(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, fake, clk := activityBot(&calls)
	b.stalk = map[string]*stalkWatch{"somechannel": {target: "stan", last: "before"}}
	fake.states["9"] = activity.States{activity.Stalk: false}

	// Any !stalk call would panic on the fake's missing GetStalkTarget.
	b.handleWebhookMessage(chatEvent("m1", "42", "alice", "!stalk", false))
	b.handleWebhookMessage(chatEvent("m2", "50", "modguy", "!stalk clear", true))
	b.handleWebhookMessage(chatEvent("m3", "60", "Stan", "while paused", false))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("replied while paused: %q", got)
	}
	if target, last, ok := b.stalkWatchFor("somechannel"); !ok || target != "stan" || last != "before" {
		t.Fatalf("watch = %q %q %v, want it untouched", target, last, ok)
	}

	fake.states["9"] = nil
	clk.advance(activityCacheTTL)
	b.handleWebhookMessage(chatEvent("m4", "60", "Stan", "back on", false))
	if _, last, _ := b.stalkWatchFor("somechannel"); last != "back on" {
		t.Fatalf("last = %q after resuming", last)
	}
}

// fakePausedGoalAPI is fakeGoalAPI with the Bits goal switch.
type fakePausedGoalAPI struct {
	*fakeGoalAPI
	on bool
}

func (f *fakePausedGoalAPI) GetChannelActivities(context.Context, string) (activity.States, error) {
	return activity.States{activity.BitsGoal: f.on}, nil
}

func TestPausedGoalIsSilent(t *testing.T) {
	t.Parallel()
	b, goals, _, clk := goalBot(t)
	goals.status.Goal = activeGoal(120, 500)
	fake := &fakePausedGoalAPI{fakeGoalAPI: goals}
	b.coreAPI = fake
	b.activities = newActivityCache()
	b.activities.now = clk.now

	for i, text := range []string{"!goal", "!goal cancel", "!goal 500 chaos Title", "hey !goal"} {
		if got := modSays(b, clk, fmt.Sprint("off", i), text); len(got) != 0 {
			t.Errorf("%q replied while paused: %q", text, got)
		}
	}
	if calls := goals.callList(); len(calls) != 0 {
		t.Fatalf("core-api goal calls while paused: %v", calls)
	}

	fake.on = true
	clk.advance(activityCacheTTL)
	if got := modSays(b, clk, "on", "!goal"); len(got) != 1 {
		t.Fatalf("says after resuming = %q", got)
	}
}

func TestPausedAutoShoutKeepsTheList(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, fake, clk := activityBot(&calls)
	b.autoShout = map[string][]string{"somechannel": {"pal", "friend"}}
	fake.states["9"] = activity.States{activity.AutoShout: false}

	b.handleWebhookMessage(chatEvent("m1", "42", "pal", "hello", false))
	if got := drainSays(b); len(got) != 0 {
		t.Fatalf("shouted while paused: %q", got)
	}
	if list, _ := autoShoutList(b, "somechannel"); !slices.Equal(list, []string{"pal", "friend"}) {
		t.Fatalf("list = %v, want it untouched", list)
	}

	fake.states["9"] = activity.States{activity.AutoShout: true}
	clk.advance(activityCacheTTL)
	b.handleWebhookMessage(chatEvent("m2", "42", "pal", "hello again", false))
	if got := drainSays(b); len(got) != 1 {
		t.Fatalf("says after resuming = %q, want one shoutout", got)
	}
}

func TestActivityLookupsAreCachedAndFailSoft(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b, fake, clk := activityBot(&calls)

	fake.err = errors.New("core-api down")
	for range 3 {
		if !b.activityEnabled("9", activity.Dad) {
			t.Fatal("a failed first lookup must leave the activity on")
		}
	}
	if fake.lookups != 1 || !fake.bounded {
		t.Fatalf("lookups = %d (bounded %v), want one bounded lookup per TTL", fake.lookups, fake.bounded)
	}

	fake.err, fake.states["9"] = nil, activity.States{activity.Dad: false}
	clk.advance(activityCacheTTL)
	if b.activityEnabled("9", activity.Dad) {
		t.Fatal("still on after a successful lookup said off")
	}

	fake.err = errors.New("core-api down")
	clk.advance(activityCacheTTL)
	if b.activityEnabled("9", activity.Dad) {
		t.Fatal("an outage un-paused the activity")
	}
}

func TestActivityCacheIsBounded(t *testing.T) {
	t.Parallel()
	c := newActivityCache()
	c.maxSize = 3
	for i := range 20 {
		c.put(fmt.Sprint(i), nil)
	}
	if len(c.entries) > 3 {
		t.Fatalf("%d entries, cap is 3", len(c.entries))
	}
	if _, fresh := c.get("19"); !fresh {
		t.Fatal("the newest entry was evicted")
	}
}
