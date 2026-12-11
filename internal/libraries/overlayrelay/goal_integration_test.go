//go:build integration

// Runs Bits goal counting through the relay's transactional ingest
// (IngestWith + GoalEffect) against a real Postgres with database/init.sql,
// database/overlay-relay.sql and every prod-apply-*.sql applied: the CI
// "db-migrations" job.
//
//	go test -tags integration ./internal/libraries/overlayrelay/ -run Integration
package overlayrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/upper/db/v4"
)

// goalFixture is one broadcaster (a users row) with a relay service.
type goalFixture struct {
	t        *testing.T
	sess     db.Session
	svc      Service
	goals    bitsgoals.Store
	twitchID string
	userID   int
	tag      string
}

func newGoalFixture(t *testing.T) *goalFixture {
	t.Helper()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	opts := *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection]
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()

	tag := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	twitchID, login := "96"+tag, "it_goal_"+tag
	if _, err := sess.SQL().ExecContext(ctx,
		`INSERT INTO nivek.users (twitch_id, twitch_login, twitch_display_name) VALUES ($1, $2, $2)`, twitchID, login); err != nil {
		t.Fatal(err)
	}
	var userID int
	row, err := sess.SQL().QueryRowContext(ctx, `SELECT id FROM nivek.users WHERE twitch_id = $1`, twitchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.bits_goal_contribution
			 WHERE goal_id IN (SELECT id FROM nivek.bits_goal WHERE channel_twitch_id = $1)`, twitchID)
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.bits_goal WHERE channel_twitch_id = $1`, twitchID)
		// overlay_event rows cascade with the user.
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE twitch_id = $1`, twitchID)
	})

	return &goalFixture{
		t: t, sess: sess, tag: tag, twitchID: twitchID, userID: userID,
		svc:   NewService(pgOnlyNivek{pg: mgr, logger: logger}),
		goals: bitsgoals.NewStore(sess),
	}
}

func (f *goalFixture) createGoal(target int64) bitsgoals.Goal {
	f.t.Helper()
	g, err := f.goals.CreateGoal(context.Background(), f.twitchID, "Confetti", target, "confetti")
	if err != nil {
		f.t.Fatal(err)
	}
	return g
}

func (f *goalFixture) incoming(kind Kind, id string, bits int) Incoming {
	f.t.Helper()
	var payload any
	switch kind {
	case KindCheer:
		payload = CheerPayload{UserID: "42", UserLogin: "alice", Bits: bits}
	case KindPowerUp:
		payload = PowerUpPayload{UserID: "43", UserLogin: "bob", Bits: bits, PowerUpTitle: "Confetti"}
	case KindExtension:
		payload = ExtensionPayload{UserID: "44", Bits: bits, ProductSKU: "sku"}
	}
	return Incoming{
		TwitchMessageID:   id + "-" + f.tag,
		BroadcasterUserID: f.twitchID,
		Kind:              kind,
		Payload:           mustJSON(f.t, payload),
	}
}

func (f *goalFixture) ingest(in Incoming, emit bool) IngestResult {
	f.t.Helper()
	res, err := f.svc.IngestWith(in, GoalEffect(f.twitchID, emit, nil))
	if err != nil {
		f.t.Fatalf("ingest %s: %v", in.TwitchMessageID, err)
	}
	return res
}

func (f *goalFixture) goal(id int64) bitsgoals.Goal {
	f.t.Helper()
	row, err := f.sess.SQL().QueryRowContext(context.Background(),
		`SELECT id, channel_twitch_id, title, target, effect_key, status, current, created_at, unlocked_at
		   FROM nivek.bits_goal WHERE id = $1`, id)
	if err != nil {
		f.t.Fatal(err)
	}
	var g bitsgoals.Goal
	var unlockedAt *time.Time
	if err := row.Scan(&g.ID, &g.ChannelTwitchID, &g.Title, &g.Target, &g.EffectKey, &g.Status, &g.Current, &g.CreatedAt, &unlockedAt); err != nil {
		f.t.Fatal(err)
	}
	g.UnlockedAt = unlockedAt
	return g
}

func (f *goalFixture) contributions(goalID int64) map[string]string {
	f.t.Helper()
	rows, err := f.sess.SQL().QueryContext(context.Background(),
		`SELECT source_event_id, source FROM nivek.bits_goal_contribution WHERE goal_id = $1`, goalID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, src string
		if err := rows.Scan(&id, &src); err != nil {
			f.t.Fatal(err)
		}
		out[id] = src
	}
	return out
}

func (f *goalFixture) log() []Event {
	f.t.Helper()
	events, err := f.svc.EventsAfter(f.userID, 0, MaxReplay)
	if err != nil {
		f.t.Fatal(err)
	}
	return events
}

func goalPayloadOf(t *testing.T, e Event) GoalPayload {
	t.Helper()
	var p GoalPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestIntegrationGoalCountsEachSource: cheer, power_up and extension each
// count once, append one "goal" event right after the Bits event, and a
// redelivery counts and emits nothing.
func TestIntegrationGoalCountsEachSource(t *testing.T) {
	f := newGoalFixture(t)
	g := f.createGoal(10_000)

	var current int64
	for _, tc := range []struct {
		kind   Kind
		source string
		bits   int
	}{
		{KindCheer, bitsgoals.SourceCheer, 100},
		{KindPowerUp, bitsgoals.SourcePowerUp, 500},
		{KindExtension, bitsgoals.SourceExtension, 25},
	} {
		in := f.incoming(tc.kind, "src-"+string(tc.kind), tc.bits)
		res := f.ingest(in, true)
		current += int64(tc.bits)
		if !res.IsNew || res.EffectErr != nil || len(res.FollowUps) != 1 {
			t.Fatalf("%s: res = %+v", tc.kind, res)
		}
		fu := res.FollowUps[0]
		if fu.Kind != KindGoal || fu.Seq != res.Event.Seq+1 || fu.TwitchMessageId != fmt.Sprintf("goal:%d:%d", g.ID, current) {
			t.Fatalf("%s: follow-up = %+v (event seq %d)", tc.kind, fu, res.Event.Seq)
		}
		if p := goalPayloadOf(t, fu); p != (GoalPayload{ID: g.ID, Title: "Confetti", Current: current, Target: 10_000, Status: "active", EffectKey: "confetti"}) {
			t.Fatalf("%s: payload = %+v", tc.kind, p)
		}
		if src := f.contributions(g.ID)[tc.source+":"+in.TwitchMessageID]; src != tc.source {
			t.Fatalf("%s: contribution rows = %v", tc.kind, f.contributions(g.ID))
		}

		// Redelivery: not new, no effect, nothing appended.
		before := len(f.log())
		again := f.ingest(in, true)
		if again.IsNew || len(again.FollowUps) != 0 || again.EffectErr != nil || len(f.log()) != before {
			t.Fatalf("%s replay = %+v (log %d -> %d)", tc.kind, again, before, len(f.log()))
		}
		if got := f.goal(g.ID).Current; got != current {
			t.Fatalf("%s replay changed current: %d, want %d", tc.kind, got, current)
		}
	}
	if n := len(f.contributions(g.ID)); n != 3 {
		t.Fatalf("contributions = %d, want 3", n)
	}
}

// TestIntegrationGoalUnlockEmittedOnce: the crossing contribution appends goal
// then goal_unlocked; later Bits count nothing and emit nothing.
func TestIntegrationGoalUnlockEmittedOnce(t *testing.T) {
	f := newGoalFixture(t)
	g := f.createGoal(300)

	f.ingest(f.incoming(KindCheer, "u1", 200), true)
	res := f.ingest(f.incoming(KindPowerUp, "u2", 150), true)
	if len(res.FollowUps) != 2 || res.FollowUps[0].Kind != KindGoal || res.FollowUps[1].Kind != KindGoalUnlocked ||
		res.FollowUps[1].Seq != res.FollowUps[0].Seq+1 || res.FollowUps[1].TwitchMessageId != fmt.Sprintf("goal_unlocked:%d", g.ID) {
		t.Fatalf("unlocking follow-ups = %+v", res.FollowUps)
	}
	if p := goalPayloadOf(t, res.FollowUps[1]); p.Status != "unlocked" || p.Current != 350 {
		t.Fatalf("unlock payload = %+v", p)
	}

	after := f.ingest(f.incoming(KindCheer, "u3", 1000), true)
	if !after.IsNew || len(after.FollowUps) != 0 || after.EffectErr != nil {
		t.Fatalf("after unlock = %+v", after)
	}
	unlocks := 0
	for _, e := range f.log() {
		if e.Kind == KindGoalUnlocked {
			unlocks++
		}
	}
	if unlocks != 1 || f.goal(g.ID).Current != 350 {
		t.Fatalf("unlock events = %d, current = %d", unlocks, f.goal(g.ID).Current)
	}
}

func unlockedPayloadOf(t *testing.T, e Event) GoalUnlockedPayload {
	t.Helper()
	var p GoalUnlockedPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestIntegrationGoalUnlockedTopContributor: goal_unlocked names the top
// contributor, counting the unlocking contribution itself (read in the same
// transaction), and resolves ties exactly as Store.TopContributors does.
func TestIntegrationGoalUnlockedTopContributor(t *testing.T) {
	t.Run("unlocking contribution counts", func(t *testing.T) {
		f := newGoalFixture(t)
		g := f.createGoal(300)
		f.ingest(f.incoming(KindCheer, "top-a", 100), true)          // alice 100
		res := f.ingest(f.incoming(KindPowerUp, "top-b", 250), true) // bob 250 unlocks
		if len(res.FollowUps) != 2 || res.FollowUps[1].Kind != KindGoalUnlocked {
			t.Fatalf("follow-ups = %+v", res.FollowUps)
		}
		p := unlockedPayloadOf(t, res.FollowUps[1])
		if p.GoalPayload != (GoalPayload{ID: g.ID, Title: "Confetti", Current: 350, Target: 300, Status: "unlocked", EffectKey: "confetti"}) {
			t.Fatalf("goal fields = %+v", p.GoalPayload)
		}
		if p.TopContributor == nil || *p.TopContributor != (GoalContributor{Name: "bob", Bits: 250}) {
			t.Fatalf("top_contributor = %+v, want bob 250 (the unlocking power-up)", p.TopContributor)
		}
		// The goal frame of the same contribution has no top_contributor.
		if strings.Contains(string(res.FollowUps[0].Payload), "top_contributor") {
			t.Fatalf("goal payload = %s", res.FollowUps[0].Payload)
		}
	})

	t.Run("tie resolves like TopContributors", func(t *testing.T) {
		f := newGoalFixture(t)
		g := f.createGoal(200)
		f.ingest(f.incoming(KindCheer, "tie-a", 100), true)          // alice 100, first
		res := f.ingest(f.incoming(KindPowerUp, "tie-b", 100), true) // bob 100 unlocks, later
		p := unlockedPayloadOf(t, res.FollowUps[1])
		top, err := f.goals.TopContributors(context.Background(), g.ID, 1)
		if err != nil || len(top) != 1 {
			t.Fatalf("TopContributors = %+v, %v", top, err)
		}
		want := GoalContributor{Name: top[0].DisplayName(), Bits: top[0].Bits, Anonymous: top[0].Anonymous}
		if p.TopContributor == nil || *p.TopContributor != want || want.Name != "alice" {
			t.Fatalf("top_contributor = %+v, TopContributors[0] = %+v, want alice (earliest of the tie)", p.TopContributor, top[0])
		}
	})

	t.Run("extension purchaser with no login keeps an empty name", func(t *testing.T) {
		f := newGoalFixture(t)
		f.createGoal(25)
		res := f.ingest(f.incoming(KindExtension, "ext", 25), true)
		p := unlockedPayloadOf(t, res.FollowUps[1])
		if p.TopContributor == nil || *p.TopContributor != (GoalContributor{Name: "", Bits: 25}) {
			t.Fatalf("top_contributor = %+v", p.TopContributor)
		}
	})

	t.Run("failed lookup keeps the contribution and the unlock", func(t *testing.T) {
		f := newGoalFixture(t)
		g := f.createGoal(100)
		old := newGoalTx
		newGoalTx = func(ctx context.Context, sess db.Session) bitsgoals.Tx {
			return failingTopTx{Tx: bitsgoals.NewTx(ctx, sess)}
		}
		var warned []error
		res, err := f.svc.IngestWith(f.incoming(KindCheer, "topfail", 100),
			GoalEffect(f.twitchID, true, func(err error) { warned = append(warned, err) }))
		newGoalTx = old
		if err != nil || res.EffectErr != nil || len(res.FollowUps) != 2 || len(warned) != 1 {
			t.Fatalf("res = %+v, err = %v, warned = %v", res, err, warned)
		}
		if p := unlockedPayloadOf(t, res.FollowUps[1]); p.TopContributor != nil || p.Status != "unlocked" {
			t.Fatalf("payload = %+v", p)
		}
		if cur := f.goal(g.ID).Current; cur != 100 || len(f.contributions(g.ID)) != 1 {
			t.Fatalf("contribution lost: current = %d", cur)
		}
	})
}

// failingTopTx fails the top-contributor lookup only.
type failingTopTx struct{ bitsgoals.Tx }

func (failingTopTx) TopContributor(int64) (bitsgoals.Contributor, bool, error) {
	return bitsgoals.Contributor{}, false, errors.New("lookup failed")
}

// TestIntegrationGoalNoActiveGoalOrNoDevice: with no active goal the event is
// stored and nothing else happens; with emit=false the goal counts but no goal
// event is written.
func TestIntegrationGoalNoActiveGoalOrNoDevice(t *testing.T) {
	f := newGoalFixture(t)

	res := f.ingest(f.incoming(KindCheer, "nogoal", 100), true)
	if !res.IsNew || len(res.FollowUps) != 0 || res.EffectErr != nil || len(f.log()) != 1 {
		t.Fatalf("no goal: res = %+v, log = %d", res, len(f.log()))
	}

	g := f.createGoal(1000)
	res = f.ingest(f.incoming(KindCheer, "nodevice", 100), false)
	if !res.IsNew || len(res.FollowUps) != 0 || res.EffectErr != nil || f.goal(g.ID).Current != 100 {
		t.Fatalf("no device: res = %+v, current = %d", res, f.goal(g.ID).Current)
	}
}

// failingGoalTx does the real goal write and then fails inside the same
// transaction: first with a statement on a missing table (which aborts the
// Postgres transaction), or with a panic.
type failingGoalTx struct {
	bitsgoals.Tx
	ctx   context.Context
	sess  db.Session
	panic bool
}

func (f failingGoalTx) AddContribution(c bitsgoals.Contribution) (bitsgoals.AddResult, error) {
	res, err := f.Tx.AddContribution(c)
	if err != nil {
		return res, err
	}
	if f.panic {
		panic("goal bug")
	}
	if _, err := f.sess.SQL().ExecContext(f.ctx, `SELECT 1 FROM nivek.bits_goal_no_such_table`); err != nil {
		return bitsgoals.AddResult{}, err
	}
	return res, nil
}

// TestIntegrationGoalFailureKeepsBitsEvent proves the isolation rule: a goal
// write that fails (aborting the Postgres transaction) or panics is rolled
// back to the savepoint, while the Bits event itself commits and stays in the
// log; the next event is counted normally.
func TestIntegrationGoalFailureKeepsBitsEvent(t *testing.T) {
	f := newGoalFixture(t)
	g := f.createGoal(1000)

	for _, panics := range []bool{false, true} {
		old := newGoalTx
		newGoalTx = func(ctx context.Context, sess db.Session) bitsgoals.Tx {
			return failingGoalTx{Tx: bitsgoals.NewTx(ctx, sess), ctx: ctx, sess: sess, panic: panics}
		}
		in := f.incoming(KindCheer, fmt.Sprintf("fail-%v", panics), 100)
		res, err := f.svc.IngestWith(in, GoalEffect(f.twitchID, true, nil))
		newGoalTx = old

		if err != nil {
			t.Fatalf("panic=%v: ingest error %v, want the event committed", panics, err)
		}
		if !res.IsNew || res.EffectErr == nil || len(res.FollowUps) != 0 {
			t.Fatalf("panic=%v: res = %+v", panics, res)
		}
		log := f.log()
		if last := log[len(log)-1]; last.TwitchMessageId != in.TwitchMessageID || last.Kind != KindCheer {
			t.Fatalf("panic=%v: cheer not committed; log tail = %+v", panics, last)
		}
		if cur := f.goal(g.ID).Current; cur != 0 {
			t.Fatalf("panic=%v: goal write not rolled back, current = %d", panics, cur)
		}
		if n := len(f.contributions(g.ID)); n != 0 {
			t.Fatalf("panic=%v: contribution rows = %d, want 0", panics, n)
		}
		// The failed contribution is skipped for good: a redelivery is a
		// dedupe replay of the committed event and runs no effect.
		if again := f.ingest(in, true); again.IsNew || f.goal(g.ID).Current != 0 {
			t.Fatalf("panic=%v: redelivery = %+v", panics, again)
		}
	}

	// With the store healthy again the next cheer counts and emits.
	res := f.ingest(f.incoming(KindCheer, "ok", 100), true)
	if res.EffectErr != nil || len(res.FollowUps) != 1 || f.goal(g.ID).Current != 100 {
		t.Fatalf("after failures: res = %+v, current = %d", res, f.goal(g.ID).Current)
	}
}

// TestIntegrationCurrentGoal covers the after-ready state lookup.
func TestIntegrationCurrentGoal(t *testing.T) {
	f := newGoalFixture(t)
	now := time.Now()

	if _, found, err := f.svc.CurrentGoal(f.userID, now); err != nil || found {
		t.Fatalf("none: found=%v err=%v", found, err)
	}
	if _, found, err := f.svc.CurrentGoal(-1, now); err != nil || found {
		t.Fatalf("unknown user: found=%v err=%v", found, err)
	}

	g := f.createGoal(100)
	if got, found, err := f.svc.CurrentGoal(f.userID, time.Now()); err != nil || !found || got.ID != g.ID || got.Status != "active" {
		t.Fatalf("active: %+v %v %v", got, found, err)
	}

	f.ingest(f.incoming(KindCheer, "unlock", 100), true)
	if got, found, err := f.svc.CurrentGoal(f.userID, time.Now()); err != nil || !found || got.ID != g.ID || got.Status != "unlocked" || got.Current != 100 {
		t.Fatalf("recently unlocked: %+v %v %v", got, found, err)
	}
	// Past the window: nothing.
	if _, found, err := f.svc.CurrentGoal(f.userID, time.Now().Add(GoalStateUnlockedWindow+time.Minute)); err != nil || found {
		t.Fatalf("old unlock: found=%v err=%v", found, err)
	}
}
