package overlayrelay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/upper/db/v4"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCountsTowardGoal(t *testing.T) {
	for kind, want := range map[Kind]bool{
		KindCheer: true, KindPowerUp: true, KindExtension: true,
		KindRedemption: false, KindSlots: false, KindGoal: false, KindGoalUnlocked: false,
	} {
		if got := CountsTowardGoal(kind); got != want {
			t.Errorf("CountsTowardGoal(%s) = %v, want %v", kind, got, want)
		}
	}
}

func TestBitsEventOf(t *testing.T) {
	tests := []struct {
		name  string
		event Event
		want  bitsgoals.BitsEvent
		ok    bool
	}{
		{
			name:  "cheer",
			event: Event{Kind: KindCheer, TwitchMessageId: "m1", Payload: mustJSON(t, CheerPayload{UserID: "42", UserLogin: "alice", Bits: 100})},
			want:  bitsgoals.BitsEvent{Source: bitsgoals.SourceCheer, EventID: "m1", ChatterTwitchID: "42", ChatterLogin: "alice", Bits: 100},
			ok:    true,
		},
		{
			name: "anonymous cheer drops any identity",
			event: Event{Kind: KindCheer, TwitchMessageId: "m2",
				Payload: mustJSON(t, CheerPayload{UserID: "42", UserLogin: "alice", IsAnonymous: true, Bits: 50})},
			want: bitsgoals.BitsEvent{Source: bitsgoals.SourceCheer, EventID: "m2", Bits: 50},
			ok:   true,
		},
		{
			name:  "power-up",
			event: Event{Kind: KindPowerUp, TwitchMessageId: "m3", Payload: mustJSON(t, PowerUpPayload{UserID: "43", UserLogin: "bob", Bits: 500})},
			want:  bitsgoals.BitsEvent{Source: bitsgoals.SourcePowerUp, EventID: "m3", ChatterTwitchID: "43", ChatterLogin: "bob", Bits: 500},
			ok:    true,
		},
		{
			name:  "extension keyed by transaction id",
			event: Event{Kind: KindExtension, TwitchMessageId: "tx-1", Payload: mustJSON(t, ExtensionPayload{UserID: "44", Bits: 25, ProductSKU: "sku"})},
			want:  bitsgoals.BitsEvent{Source: bitsgoals.SourceExtension, EventID: "tx-1", ChatterTwitchID: "44", Bits: 25},
			ok:    true,
		},
		{
			name:  "redemption carries no bits",
			event: Event{Kind: KindRedemption, TwitchMessageId: "m4", Payload: mustJSON(t, RedemptionPayload{UserID: "1", RewardCost: 100})},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := BitsEventOf(tc.event)
			if err != nil || ok != tc.ok || got != tc.want {
				t.Fatalf("got %+v ok=%v err=%v, want %+v ok=%v", got, ok, err, tc.want, tc.ok)
			}
		})
	}

	if _, _, err := BitsEventOf(Event{Kind: KindCheer, Payload: json.RawMessage(`not json`)}); err == nil {
		t.Fatal("bad payload: want an error")
	}
}

// fakeEffectTx records appends; it has no real session.
type fakeEffectTx struct {
	appended []Event
	err      error
}

func (f *fakeEffectTx) Context() context.Context { return context.Background() }
func (f *fakeEffectTx) Session() db.Session      { return nil }
func (f *fakeEffectTx) Append(id string, kind Kind, payload json.RawMessage) (Event, bool, error) {
	if f.err != nil {
		return Event{}, false, f.err
	}
	ev := Event{Seq: int64(len(f.appended) + 2), TwitchMessageId: id, Kind: kind, Payload: payload}
	f.appended = append(f.appended, ev)
	return ev, true, nil
}

// fakeGoalTx is a bitsgoals.Tx with a canned outcome.
type fakeGoalTx struct {
	active bitsgoals.Goal
	found  bool
	res    bitsgoals.AddResult
	err    error
	adds   []bitsgoals.Contribution
	// top, topFound and topErr are TopContributor's canned answer.
	top      bitsgoals.Contributor
	topFound bool
	topErr   error
	topCalls int
}

func (f *fakeGoalTx) GetActive(string) (bitsgoals.Goal, bool, error) { return f.active, f.found, nil }
func (f *fakeGoalTx) AddContribution(c bitsgoals.Contribution) (bitsgoals.AddResult, error) {
	f.adds = append(f.adds, c)
	return f.res, f.err
}
func (f *fakeGoalTx) Enabled(string) (bool, error) { return true, nil }
func (f *fakeGoalTx) CountedGoal(string, string) (bitsgoals.Goal, bool, error) {
	return bitsgoals.Goal{}, false, nil
}
func (f *fakeGoalTx) TopContributor(int64) (bitsgoals.Contributor, bool, error) {
	f.topCalls++
	return f.top, f.topFound, f.topErr
}

func withGoalTx(t *testing.T, tx bitsgoals.Tx) {
	t.Helper()
	old := newGoalTx
	newGoalTx = func(context.Context, db.Session) bitsgoals.Tx { return tx }
	t.Cleanup(func() { newGoalTx = old })
}

func TestGoalEffect(t *testing.T) {
	cheer := Event{UserId: 7, Seq: 1, Kind: KindCheer, TwitchMessageId: "msg-1",
		Payload: mustJSON(t, CheerPayload{UserID: "42", UserLogin: "alice", Bits: 100})}
	active := bitsgoals.Goal{ID: 9, Title: "Confetti", Target: 1000, Status: bitsgoals.StatusActive, EffectKey: "confetti"}
	progressed := active
	progressed.Current = 100
	unlocked := active
	unlocked.Current, unlocked.Status = 1000, bitsgoals.StatusUnlocked

	t.Run("counted emits one goal event with full state", func(t *testing.T) {
		withGoalTx(t, &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: progressed, Counted: true}})
		etx := &fakeEffectTx{}
		if err := GoalEffect("ch", true, nil)(etx, cheer); err != nil {
			t.Fatal(err)
		}
		if len(etx.appended) != 1 || etx.appended[0].Kind != KindGoal || etx.appended[0].TwitchMessageId != "goal:9:100" {
			t.Fatalf("appended = %+v", etx.appended)
		}
		var p GoalPayload
		if err := json.Unmarshal(etx.appended[0].Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p != (GoalPayload{ID: 9, Title: "Confetti", Current: 100, Target: 1000, Status: "active", EffectKey: "confetti"}) {
			t.Fatalf("payload = %+v", p)
		}
	})

	t.Run("unlock emits goal then goal_unlocked with the top contributor", func(t *testing.T) {
		withGoalTx(t, &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: unlocked, Counted: true, JustUnlocked: true},
			top: bitsgoals.Contributor{ChatterTwitchID: "42", ChatterLogin: "alice", Bits: 600}, topFound: true})
		etx := &fakeEffectTx{}
		if err := GoalEffect("ch", true, nil)(etx, cheer); err != nil {
			t.Fatal(err)
		}
		if len(etx.appended) != 2 || etx.appended[0].Kind != KindGoal || etx.appended[1].Kind != KindGoalUnlocked ||
			etx.appended[1].TwitchMessageId != "goal_unlocked:9" {
			t.Fatalf("appended = %+v", etx.appended)
		}
		// The goal frame is byte-identical to a plain GoalPayload.
		wantGoal := `{"id":9,"title":"Confetti","current":1000,"target":1000,"status":"unlocked","effect_key":"confetti"}`
		if got := string(etx.appended[0].Payload); got != wantGoal {
			t.Fatalf("goal payload = %s, want %s", got, wantGoal)
		}
		wantUnlocked := `{"id":9,"title":"Confetti","current":1000,"target":1000,"status":"unlocked","effect_key":"confetti",` +
			`"top_contributor":{"name":"alice","bits":600,"anonymous":false}}`
		if got := string(etx.appended[1].Payload); got != wantUnlocked {
			t.Fatalf("goal_unlocked payload = %s, want %s", got, wantUnlocked)
		}
	})

	t.Run("goal_unlocked omits top_contributor when there is none", func(t *testing.T) {
		withGoalTx(t, &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: unlocked, Counted: true, JustUnlocked: true}})
		etx := &fakeEffectTx{}
		if err := GoalEffect("ch", true, nil)(etx, cheer); err != nil {
			t.Fatal(err)
		}
		if len(etx.appended) != 2 || string(etx.appended[0].Payload) != string(etx.appended[1].Payload) {
			t.Fatalf("appended = %+v", etx.appended)
		}
	})

	t.Run("failed top contributor lookup is warned and omitted, not rolled back", func(t *testing.T) {
		boom := errors.New("boom")
		withGoalTx(t, &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: unlocked, Counted: true, JustUnlocked: true},
			top: bitsgoals.Contributor{ChatterLogin: "alice", Bits: 1}, topFound: true, topErr: boom})
		etx := &fakeEffectTx{}
		var warned []error
		if err := GoalEffect("ch", true, func(err error) { warned = append(warned, err) })(etx, cheer); err != nil {
			t.Fatalf("err = %v, want nil (display-only lookup)", err)
		}
		if len(warned) != 1 || !errors.Is(warned[0], boom) {
			t.Fatalf("warned = %v", warned)
		}
		if len(etx.appended) != 2 || etx.appended[1].Kind != KindGoalUnlocked ||
			strings.Contains(string(etx.appended[1].Payload), "top_contributor") {
			t.Fatalf("appended = %+v", etx.appended)
		}
		// A nil warn is allowed.
		etx = &fakeEffectTx{}
		if err := GoalEffect("ch", true, nil)(etx, cheer); err != nil || len(etx.appended) != 2 {
			t.Fatalf("nil warn: err=%v appended=%+v", err, etx.appended)
		}
	})

	t.Run("progress without unlock does not look up the top contributor", func(t *testing.T) {
		gtx := &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: progressed, Counted: true}}
		withGoalTx(t, gtx)
		if err := GoalEffect("ch", true, nil)(&fakeEffectTx{}, cheer); err != nil || gtx.topCalls != 0 {
			t.Fatalf("err=%v topCalls=%d", err, gtx.topCalls)
		}
	})

	t.Run("not counted, no goal, or no device emits nothing", func(t *testing.T) {
		cases := map[string]struct {
			tx   *fakeGoalTx
			emit bool
		}{
			"replay":    {&fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: progressed}}, true},
			"no goal":   {&fakeGoalTx{}, true},
			"no device": {&fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: progressed, Counted: true}}, false},
		}
		for name, tc := range cases {
			withGoalTx(t, tc.tx)
			etx := &fakeEffectTx{}
			if err := GoalEffect("ch", tc.emit, nil)(etx, cheer); err != nil || len(etx.appended) != 0 {
				t.Fatalf("%s: err=%v appended=%+v", name, err, etx.appended)
			}
		}
	})

	t.Run("non-bits kind does not touch the goal", func(t *testing.T) {
		gtx := &fakeGoalTx{active: active, found: true}
		withGoalTx(t, gtx)
		red := Event{Kind: KindRedemption, TwitchMessageId: "m", Payload: mustJSON(t, RedemptionPayload{})}
		if err := GoalEffect("ch", true, nil)(&fakeEffectTx{}, red); err != nil || len(gtx.adds) != 0 {
			t.Fatalf("err=%v adds=%v", err, gtx.adds)
		}
	})

	t.Run("errors are returned so IngestWith can roll them back", func(t *testing.T) {
		boom := errors.New("boom")
		withGoalTx(t, &fakeGoalTx{active: active, found: true, err: boom})
		if err := GoalEffect("ch", true, nil)(&fakeEffectTx{}, cheer); !errors.Is(err, boom) {
			t.Fatalf("store error: %v", err)
		}
		withGoalTx(t, &fakeGoalTx{active: active, found: true, res: bitsgoals.AddResult{Goal: progressed, Counted: true}})
		if err := GoalEffect("ch", true, nil)(&fakeEffectTx{err: boom}, cheer); !errors.Is(err, boom) {
			t.Fatalf("append error: %v", err)
		}
	})
}

func TestGoalUnlockedPayloadJSON(t *testing.T) {
	g := bitsgoals.Goal{ID: 9, Title: "Confetti", Target: 1000, Current: 1200, Status: "unlocked", EffectKey: "confetti"}
	const base = `"id":9,"title":"Confetti","current":1200,"target":1000,"status":"unlocked","effect_key":"confetti"`
	tests := []struct {
		name  string
		top   bitsgoals.Contributor
		found bool
		want  string
	}{
		{"named", bitsgoals.Contributor{ChatterTwitchID: "42", ChatterLogin: "alice", Bits: 700}, true,
			`{` + base + `,"top_contributor":{"name":"alice","bits":700,"anonymous":false}}`},
		{"anonymous pool is labelled Anonymous", bitsgoals.Contributor{ChatterTwitchID: bitsgoals.AnonymousChatterID, Bits: 900, Anonymous: true}, true,
			`{` + base + `,"top_contributor":{"name":"Anonymous","bits":900,"anonymous":true}}`},
		{"empty login stays empty", bitsgoals.Contributor{ChatterTwitchID: "44", Bits: 25}, true,
			`{` + base + `,"top_contributor":{"name":"","bits":25,"anonymous":false}}`},
		{"none is omitted", bitsgoals.Contributor{}, false, `{` + base + `}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := string(mustJSON(t, NewGoalUnlockedPayload(g, tc.top, tc.found)))
			if got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
	// The plain goal payload is unchanged.
	if got := string(mustJSON(t, NewGoalPayload(g))); got != `{`+base+`}` {
		t.Fatalf("GoalPayload = %s", got)
	}
}

func TestCallEffectRecoversPanic(t *testing.T) {
	err := callEffect(func(EffectTx, Event) error { panic("goal bug") }, &fakeEffectTx{}, Event{})
	if err == nil || !strings.Contains(err.Error(), "goal bug") {
		t.Fatalf("err = %v, want the recovered panic", err)
	}
}

func TestGoalStateFrameJSON(t *testing.T) {
	g := bitsgoals.Goal{ID: 9, Title: "Confetti", Target: 1000, Current: 250, Status: "active", EffectKey: "confetti"}
	frame, err := GoalStateFrame(g, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"event","event":{"seq":0,"id":"goal_state:9:250","kind":"goal","data":{"id":9,"title":"Confetti","current":250,"target":1000,"status":"active","effect_key":"confetti"},"ts":"2026-12-10T12:00:00Z"}}`
	if string(got) != want {
		t.Fatalf("frame JSON\n got %s\nwant %s", got, want)
	}
}
