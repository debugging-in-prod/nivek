package overlayrelay

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

// memGoalTx is a stateful one-goal bitsgoals.Tx with AddContribution's rules
// (only an active goal counts, one count per source event id, the add that
// reaches the target unlocks it). TopContributor mirrors the SQL's exclusion
// of bitsgoals.ManualChatterID; the SQL itself is covered by the integration
// tests.
type memGoalTx struct {
	goal    bitsgoals.Goal
	seen    map[string]bool
	byUser  map[string]int64
	order   []string
	topSeen int
}

func newMemGoalTx(target int64) *memGoalTx {
	return &memGoalTx{
		goal:   bitsgoals.Goal{ID: 9, ChannelTwitchID: "ch", Title: "Chaos Mode", Target: target, Status: bitsgoals.StatusActive, EffectKey: "chaos"},
		seen:   map[string]bool{},
		byUser: map[string]int64{},
	}
}

func (m *memGoalTx) GetActive(string) (bitsgoals.Goal, bool, error) {
	return m.goal, m.goal.Status == bitsgoals.StatusActive, nil
}

func (m *memGoalTx) AddContribution(c bitsgoals.Contribution) (bitsgoals.AddResult, error) {
	if m.goal.Status != bitsgoals.StatusActive || m.seen[c.SourceEventID] {
		return bitsgoals.AddResult{Goal: m.goal}, nil
	}
	m.seen[c.SourceEventID] = true
	if _, ok := m.byUser[c.ChatterTwitchID]; !ok {
		m.order = append(m.order, c.ChatterTwitchID)
	}
	m.byUser[c.ChatterTwitchID] += c.Bits
	m.goal.Current += c.Bits
	unlocked := m.goal.Current >= m.goal.Target
	if unlocked {
		m.goal.Status = bitsgoals.StatusUnlocked
	}
	return bitsgoals.AddResult{Goal: m.goal, Counted: true, JustUnlocked: unlocked}, nil
}

// CountedGoal: every counted key belongs to the one goal.
func (m *memGoalTx) Enabled(string) (bool, error) { return true, nil }

func (m *memGoalTx) CountedGoal(_, sourceEventID string) (bitsgoals.Goal, bool, error) {
	if !m.seen[sourceEventID] {
		return bitsgoals.Goal{}, false, nil
	}
	return m.goal, true, nil
}

func (m *memGoalTx) TopContributor(int64) (bitsgoals.Contributor, bool, error) {
	m.topSeen++
	var best bitsgoals.Contributor
	found := false
	for _, id := range m.order {
		if id == bitsgoals.ManualChatterID {
			continue
		}
		if !found || m.byUser[id] > best.Bits {
			best, found = bitsgoals.Contributor{ChatterTwitchID: id, ChatterLogin: "user" + id, Bits: m.byUser[id]}, true
		}
	}
	return best, found, nil
}

func addReq(bits int64, id string) bitsgoals.AddRequest {
	return bitsgoals.AddRequest{ChannelTwitchID: "ch", Bits: bits, MessageID: id}
}

func runManualAdd(t *testing.T, req bitsgoals.AddRequest, emit bool) (bitsgoals.AddResult, []Event, error) {
	t.Helper()
	etx := &fakeEffectTx{}
	var res bitsgoals.AddResult
	err := callEffect(manualAddEffect(req, emit, nil, &res), etx, Event{})
	return res, etx.appended, err
}

func kindsOf(events []Event) string {
	var out []string
	for _, e := range events {
		out = append(out, string(e.Kind)+"="+e.TwitchMessageId)
	}
	return strings.Join(out, ",")
}

// No t.Parallel in this file: withGoalTx swaps a package variable.

func TestManualAddEmitsGoalEventWithAddedAmount(t *testing.T) {
	withGoalTx(t, newMemGoalTx(500))
	res, events, err := runManualAdd(t, addReq(120, "m1"), true)
	if err != nil || !res.Counted || res.JustUnlocked || res.Goal.Current != 120 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if kindsOf(events) != "goal=goal:9:120" {
		t.Fatalf("events = %s", kindsOf(events))
	}
	// Byte-identical to the goal frame real Bits produce for the same state.
	want := `{"id":9,"title":"Chaos Mode","current":120,"target":500,"status":"active","effect_key":"chaos"}`
	if got := string(events[0].Payload); got != want {
		t.Fatalf("payload = %s, want %s", got, want)
	}
}

func TestManualAddUnlockEmitsGoalUnlockedExactlyOnce(t *testing.T) {
	gtx := newMemGoalTx(500)
	withGoalTx(t, gtx)
	cheer := Event{UserId: 7, Kind: KindCheer, TwitchMessageId: "cheer-1",
		Payload: mustJSON(t, CheerPayload{UserID: "42", UserLogin: "user42", Bits: 100})}

	// A real cheer first, then a manual add that reaches the target.
	if err := GoalEffect("ch", true, nil)(&fakeEffectTx{}, cheer); err != nil {
		t.Fatal(err)
	}
	res, events, err := runManualAdd(t, addReq(400, "m1"), true)
	if err != nil || !res.Counted || !res.JustUnlocked || res.Goal.Status != bitsgoals.StatusUnlocked {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if kindsOf(events) != "goal=goal:9:500,goal_unlocked=goal_unlocked:9" {
		t.Fatalf("events = %s", kindsOf(events))
	}
	var up GoalUnlockedPayload
	if err := json.Unmarshal(events[1].Payload, &up); err != nil {
		t.Fatal(err)
	}
	// The thank-you goes to the real cheerer, never to the 400 Bit test add.
	if up.TopContributor == nil || up.TopContributor.Name != "user42" || up.TopContributor.Bits != 100 {
		t.Fatalf("top_contributor = %+v", up.TopContributor)
	}

	// A later manual add and a later real cheer are not counted and emit
	// nothing: the goal unlocked once.
	if _, _, err := runManualAdd(t, addReq(50, "m2"), true); !errors.Is(err, bitsgoals.ErrNoActiveGoal) {
		t.Fatalf("manual add after unlock: err = %v", err)
	}
	// A redelivery of the unlocking add is a silent replay, not "no goal".
	if res, events, err := runManualAdd(t, addReq(400, "m1"), true); err != nil || res.Counted || res.JustUnlocked ||
		res.Goal.Status != bitsgoals.StatusUnlocked || len(events) != 0 {
		t.Fatalf("replay after unlock: res=%+v err=%v events=%s", res, err, kindsOf(events))
	}
	cheer2 := cheer
	cheer2.TwitchMessageId = "cheer-2"
	etx := &fakeEffectTx{}
	if err := GoalEffect("ch", true, nil)(etx, cheer2); err != nil || len(etx.appended) != 0 {
		t.Fatalf("cheer after unlock: err=%v events=%s", err, kindsOf(etx.appended))
	}
	if gtx.goal.Current != 500 || gtx.topSeen != 1 {
		t.Fatalf("current=%d topSeen=%d", gtx.goal.Current, gtx.topSeen)
	}
}

func TestManualAddOnlyAddsOmitTopContributor(t *testing.T) {
	withGoalTx(t, newMemGoalTx(100))
	if _, _, err := runManualAdd(t, addReq(60, "m1"), true); err != nil {
		t.Fatal(err)
	}
	_, events, err := runManualAdd(t, addReq(60, "m2"), true)
	if err != nil || kindsOf(events) != "goal=goal:9:120,goal_unlocked=goal_unlocked:9" {
		t.Fatalf("err=%v events=%s", err, kindsOf(events))
	}
	if strings.Contains(string(events[1].Payload), "top_contributor") {
		t.Fatalf("a test add was named as top contributor: %s", events[1].Payload)
	}
}

func TestManualAddRealUnlockAfterManualProgress(t *testing.T) {
	gtx := newMemGoalTx(500)
	withGoalTx(t, gtx)
	if _, _, err := runManualAdd(t, addReq(450, "m1"), true); err != nil {
		t.Fatal(err)
	}
	cheer := Event{UserId: 7, Kind: KindCheer, TwitchMessageId: "cheer-1",
		Payload: mustJSON(t, CheerPayload{UserID: "42", UserLogin: "user42", Bits: 50})}
	etx := &fakeEffectTx{}
	if err := GoalEffect("ch", true, nil)(etx, cheer); err != nil {
		t.Fatal(err)
	}
	if kindsOf(etx.appended) != "goal=goal:9:500,goal_unlocked=goal_unlocked:9" {
		t.Fatalf("events = %s", kindsOf(etx.appended))
	}
	var up GoalUnlockedPayload
	if err := json.Unmarshal(etx.appended[1].Payload, &up); err != nil {
		t.Fatal(err)
	}
	if up.TopContributor == nil || up.TopContributor.Name != "user42" || up.TopContributor.Bits != 50 {
		t.Fatalf("top_contributor = %+v", up.TopContributor)
	}
}

func TestManualAddNoGoalReplayAndNoDevice(t *testing.T) {
	t.Run("no active goal", func(t *testing.T) {
		withGoalTx(t, &fakeGoalTx{})
		if _, events, err := runManualAdd(t, addReq(5, "m1"), true); !errors.Is(err, bitsgoals.ErrNoActiveGoal) || len(events) != 0 {
			t.Fatalf("err=%v events=%s", err, kindsOf(events))
		}
	})
	t.Run("replayed message", func(t *testing.T) {
		withGoalTx(t, newMemGoalTx(500))
		if _, _, err := runManualAdd(t, addReq(5, "m1"), true); err != nil {
			t.Fatal(err)
		}
		res, events, err := runManualAdd(t, addReq(5, "m1"), true)
		if err != nil || res.Counted || res.Goal.Current != 5 || len(events) != 0 {
			t.Fatalf("res=%+v err=%v events=%s", res, err, kindsOf(events))
		}
	})
	t.Run("no device counts without events", func(t *testing.T) {
		gtx := newMemGoalTx(10)
		withGoalTx(t, gtx)
		res, events, err := runManualAdd(t, addReq(10, "m1"), false)
		if err != nil || !res.JustUnlocked || len(events) != 0 || gtx.topSeen != 0 {
			t.Fatalf("res=%+v err=%v events=%s topSeen=%d", res, err, kindsOf(events), gtx.topSeen)
		}
	})
	t.Run("append failure is returned so the add rolls back", func(t *testing.T) {
		withGoalTx(t, newMemGoalTx(500))
		boom := errors.New("boom")
		var res bitsgoals.AddResult
		if err := callEffect(manualAddEffect(addReq(5, "m1"), true, nil, &res), &fakeEffectTx{err: boom}, Event{}); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}
