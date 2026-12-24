//go:build integration

// Runs the Bits goals store against a real Postgres with database/init.sql
// (and the prod-apply files) applied: the CI "db-migrations" job. Uses the
// same POSTGRES_* env vars and connection path as core-api.
//
//	go test -tags integration ./internal/libraries/bitsgoals/ -run Integration
package bitsgoals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/upper/db/v4"
)

func integrationSession(t *testing.T) db.Session {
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
	return sess
}

// testTag is unique per test run; channel ids and source event ids are built
// from it so runs never collide with each other or with real rows.
func testTag() string {
	return fmt.Sprint(time.Now().UnixNano() % 1_000_000_000_000)
}

// uniqueChannels returns channel ids no other test row uses, and removes every
// goal (and its contributions) for them afterwards.
func uniqueChannels(t *testing.T, sess db.Session, n int) []string {
	t.Helper()
	tag := testTag()
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("it_bitsgoal_%s_%d", tag, i)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, ch := range out {
			_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.`+TableContribution+
				` WHERE goal_id IN (SELECT id FROM nivek.`+TableGoal+` WHERE channel_twitch_id = $1)`, ch)
			_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.`+TableGoal+` WHERE channel_twitch_id = $1`, ch)
		}
	})
	return out
}

func add(t *testing.T, store Store, c Contribution) AddResult {
	t.Helper()
	var res AddResult
	if err := store.InTx(context.Background(), func(tx Tx) error {
		var err error
		res, err = tx.AddContribution(c)
		return err
	}); err != nil {
		t.Fatalf("add %+v: %v", c, err)
	}
	return res
}

func contributionRows(t *testing.T, sess db.Session, goalID int64) (rows int, sum int64) {
	t.Helper()
	row, err := sess.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*), COALESCE(SUM(bits), 0) FROM nivek.bits_goal_contribution WHERE goal_id = $1`, goalID)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&rows, &sum); err != nil {
		t.Fatal(err)
	}
	return rows, sum
}

func TestIntegrationBitsGoalLifecycle(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 2)
	ev := "it_bitsgoal_evt_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)

	if _, found, err := store.GetActive(ctx, ch[0]); err != nil || found {
		t.Fatalf("get active before create: found=%v err=%v", found, err)
	}
	if _, err := store.Cancel(ctx, ch[0]); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("cancel with no goal: err = %v, want ErrNoActiveGoal", err)
	}

	g, err := store.CreateGoal(ctx, ch[0], "  Confetti rain  ", 500, " confetti ")
	if err != nil {
		t.Fatal(err)
	}
	if g.ID <= 0 || g.Title != "Confetti rain" || g.EffectKey != "confetti" || g.Status != StatusActive ||
		g.Current != 0 || g.Target != 500 || g.UnlockedAt != nil || g.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", g)
	}
	if got, found, err := store.GetActive(ctx, ch[0]); err != nil || !found || got.ID != g.ID {
		t.Fatalf("get active = %+v, %v, %v", got, found, err)
	}

	// One active goal per channel: a second create fails cleanly, the other
	// channel is unaffected.
	if _, err := store.CreateGoal(ctx, ch[0], "Another", 100, ""); !errors.Is(err, ErrActiveGoalExists) {
		t.Fatalf("second create: err = %v, want ErrActiveGoalExists", err)
	}
	other, err := store.CreateGoal(ctx, ch[1], "Other channel", 100, "")
	if err != nil {
		t.Fatalf("create in other channel: %v", err)
	}

	// Idempotent replay: the same source event counts once.
	c1 := Contribution{GoalID: g.ID, SourceEventID: ev + "1", ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 100, Source: SourceCheer}
	r := add(t, store, c1)
	if !r.Counted || r.JustUnlocked || r.Goal.Current != 100 || r.Goal.Status != StatusActive {
		t.Fatalf("first add = %+v", r)
	}
	r = add(t, store, c1)
	if r.Counted || r.JustUnlocked || r.Goal.Current != 100 {
		t.Fatalf("replay = %+v, want not counted, current 100", r)
	}
	// A replay of the same event id with different details still does not count.
	c1b := c1
	c1b.Bits = 400
	if r = add(t, store, c1b); r.Counted || r.Goal.Current != 100 {
		t.Fatalf("replay with other bits = %+v", r)
	}
	// An event id already used for one goal never counts toward another.
	if r = add(t, store, Contribution{GoalID: other.ID, SourceEventID: ev + "1", ChatterTwitchID: "u1", Bits: 50, Source: SourceCheer}); r.Counted || r.Goal.Current != 0 {
		t.Fatalf("cross-goal replay = %+v", r)
	}

	// Progress only grows, and the overshoot unlocks exactly once.
	r = add(t, store, Contribution{GoalID: g.ID, SourceEventID: ev + "2", ChatterTwitchID: "u2", ChatterLogin: "bob", Bits: 300, Source: SourcePowerUp})
	if !r.Counted || r.JustUnlocked || r.Goal.Current != 400 {
		t.Fatalf("second contribution = %+v", r)
	}
	r = add(t, store, Contribution{GoalID: g.ID, SourceEventID: ev + "3", ChatterTwitchID: "u3", ChatterLogin: "carol", Bits: 250, Source: SourceExtension})
	if !r.Counted || !r.JustUnlocked || r.Goal.Status != StatusUnlocked || r.Goal.Current != 650 || r.Goal.UnlockedAt == nil {
		t.Fatalf("overshoot = %+v, want counted, just unlocked, current 650", r)
	}
	unlockedAt := *r.Goal.UnlockedAt

	// After unlock: a replay and a brand-new event are both ignored, and
	// nothing is recorded for them.
	if r = add(t, store, Contribution{GoalID: g.ID, SourceEventID: ev + "3", ChatterTwitchID: "u3", Bits: 250, Source: SourceExtension}); r.Counted || r.JustUnlocked || r.Goal.Current != 650 {
		t.Fatalf("replay after unlock = %+v", r)
	}
	if r = add(t, store, Contribution{GoalID: g.ID, SourceEventID: ev + "4", ChatterTwitchID: "u4", Bits: 999, Source: SourceCheer}); r.Counted || r.JustUnlocked || r.Goal.Current != 650 ||
		r.Goal.Status != StatusUnlocked || !r.Goal.UnlockedAt.Equal(unlockedAt) {
		t.Fatalf("new event after unlock = %+v", r)
	}
	if rows, sum := contributionRows(t, sess, g.ID); rows != 3 || sum != 650 {
		t.Fatalf("contribution rows=%d sum=%d, want 3 rows summing to 650", rows, sum)
	}

	// Unlocked is terminal: no longer active, Cancel never touches it, and a
	// new goal is allowed.
	if _, found, err := store.GetActive(ctx, ch[0]); err != nil || found {
		t.Fatalf("get active after unlock: found=%v err=%v", found, err)
	}
	if _, err := store.Cancel(ctx, ch[0]); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("cancel after unlock: err = %v, want ErrNoActiveGoal", err)
	}
	var status string
	if row, err := sess.SQL().QueryRowContext(ctx, `SELECT status FROM nivek.bits_goal WHERE id = $1`, g.ID); err != nil {
		t.Fatal(err)
	} else if err := row.Scan(&status); err != nil || status != StatusUnlocked {
		t.Fatalf("unlocked goal status = %q, %v", status, err)
	}
	g2, err := store.CreateGoal(ctx, ch[0], "Round two", 1000, "")
	if err != nil {
		t.Fatalf("create after unlock: %v", err)
	}

	// Cancel: contributions after it are ignored, and a new goal is allowed.
	add(t, store, Contribution{GoalID: g2.ID, SourceEventID: ev + "5", ChatterTwitchID: "u1", Bits: 10, Source: SourceCheer})
	cancelled, err := store.Cancel(ctx, ch[0])
	if err != nil || cancelled.ID != g2.ID || cancelled.Status != StatusCancelled || cancelled.Current != 10 {
		t.Fatalf("cancel = %+v, %v", cancelled, err)
	}
	if r = add(t, store, Contribution{GoalID: g2.ID, SourceEventID: ev + "6", ChatterTwitchID: "u1", Bits: 5000, Source: SourceCheer}); r.Counted || r.JustUnlocked ||
		r.Goal.Status != StatusCancelled || r.Goal.Current != 10 {
		t.Fatalf("add to cancelled = %+v", r)
	}
	if _, err := store.Cancel(ctx, ch[0]); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("second cancel: err = %v, want ErrNoActiveGoal", err)
	}
	if _, err := store.CreateGoal(ctx, ch[0], "Round three", 10, ""); err != nil {
		t.Fatalf("create after cancel: %v", err)
	}

	// Unknown goal id.
	err = store.InTx(ctx, func(tx Tx) error {
		_, err := tx.AddContribution(Contribution{GoalID: 1 << 62, SourceEventID: ev + "7", ChatterTwitchID: "u1", Bits: 1, Source: SourceCheer})
		return err
	})
	if !errors.Is(err, ErrGoalNotFound) {
		t.Fatalf("unknown goal: err = %v, want ErrGoalNotFound", err)
	}
}

// TestIntegrationBitsGoalConcurrentUnlock races many contributions at a goal
// whose target several of them could cross: exactly one unlocks it, and
// current equals the sum of the counted contributions.
func TestIntegrationBitsGoalConcurrentUnlock(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)
	ev := "it_bitsgoal_cc_" + testTag() + "_"
	store := NewStore(sess)
	g, err := store.CreateGoal(context.Background(), ch[0], "Race", 1000, "")
	if err != nil {
		t.Fatal(err)
	}

	const workers = 20
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		unlocks  int
		counted  int64
		failures []error
	)
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Every event id is sent twice to also race replays.
			for range 2 {
				var res AddResult
				err := store.InTx(context.Background(), func(tx Tx) error {
					var err error
					res, err = tx.AddContribution(Contribution{GoalID: g.ID, SourceEventID: fmt.Sprintf("%s%d", ev, i),
						ChatterTwitchID: fmt.Sprintf("u%d", i), Bits: 100, Source: SourceCheer})
					return err
				})
				mu.Lock()
				if err != nil {
					failures = append(failures, err)
				}
				if res.JustUnlocked {
					unlocks++
				}
				if res.Counted {
					counted += 100
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(failures) > 0 {
		t.Fatalf("errors: %v", failures)
	}
	if unlocks != 1 {
		t.Fatalf("unlocks = %d, want exactly 1", unlocks)
	}
	// Ten 100-bit contributions reach the 1000 target; the rest are ignored.
	rows, sum := contributionRows(t, sess, g.ID)
	if counted != 1000 || rows != 10 || sum != 1000 {
		t.Fatalf("counted=%d rows=%d sum=%d, want 1000 over 10 rows", counted, rows, sum)
	}
}

// TestIntegrationBitsGoalTopContributors checks the ordering: total DESC, then
// earliest first contribution, then chatter id; latest login shown; LIMIT
// applied; other goals never mixed in.
func TestIntegrationBitsGoalTopContributors(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 2)
	ev := "it_bitsgoal_top_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)
	g, err := store.CreateGoal(ctx, ch[0], "Top", MaxTarget, "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateGoal(ctx, ch[1], "Other", MaxTarget, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.TopContributors(ctx, g.ID, 5); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty = %v, %v", got, err)
	}

	for i, c := range []Contribution{
		{GoalID: g.ID, ChatterTwitchID: "u1", ChatterLogin: "alice_old", Bits: 100},
		{GoalID: g.ID, ChatterTwitchID: "u3", ChatterLogin: "carol", Bits: 300},
		{GoalID: g.ID, ChatterTwitchID: "u2", ChatterLogin: "bob", Bits: 300},   // ties carol, first contributed later
		{GoalID: g.ID, ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 400}, // alice totals 500
		{GoalID: g.ID, ChatterTwitchID: "u4", ChatterLogin: "dave", Bits: 50},
		{GoalID: other.ID, ChatterTwitchID: "u9", ChatterLogin: "other", Bits: 99999},
	} {
		c.SourceEventID = fmt.Sprintf("%s%d", ev, i)
		c.Source = SourceCheer
		add(t, store, c)
	}
	// u5 and u6 tie on total and on first-contribution time (same
	// transaction, so the same now()): the chatter id decides.
	if err := store.InTx(ctx, func(tx Tx) error {
		for _, id := range []string{"u6", "u5"} {
			if _, err := tx.AddContribution(Contribution{GoalID: g.ID, SourceEventID: ev + id, ChatterTwitchID: id, ChatterLogin: id, Bits: 20, Source: SourcePowerUp}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got, err := store.TopContributors(ctx, g.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Contributor{
		{ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 500},
		{ChatterTwitchID: "u3", ChatterLogin: "carol", Bits: 300},
		{ChatterTwitchID: "u2", ChatterLogin: "bob", Bits: 300},
		{ChatterTwitchID: "u4", ChatterLogin: "dave", Bits: 50},
		{ChatterTwitchID: "u5", ChatterLogin: "u5", Bits: 20},
		{ChatterTwitchID: "u6", ChatterLogin: "u6", Bits: 20},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("top = %v, want %v", got, want)
	}
	if got, err := store.TopContributors(ctx, g.ID, 2); err != nil || fmt.Sprint(got) != fmt.Sprint(want[:2]) {
		t.Fatalf("top 2 = %v, %v", got, err)
	}
}

// TestIntegrationBitsGoalAnonymousContributors: a goal funded by several
// anonymous cheers and named chatters. The anonymous Bits pool into one row
// labelled Anonymous (no login, never a fake one), named rows are not
// flagged, and the totals match the goal's current.
func TestIntegrationBitsGoalAnonymousContributors(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ev := "it_bitsgoal_anon_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)
	g, err := store.CreateGoal(ctx, ch, "Chaos Mode", 1000, "chaos")
	if err != nil {
		t.Fatal(err)
	}

	for i, e := range []BitsEvent{
		{Source: SourceCheer, ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 120},
		{Source: SourceCheer, Bits: 50}, // anonymous
		{Source: SourcePowerUp, ChatterTwitchID: "u2", ChatterLogin: "bob", Bits: 80},
		{Source: SourceCheer, ChatterLogin: "spoofed", Bits: 40}, // anonymous: a login without an id is dropped
		{Source: SourceExtension, ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 30},
	} {
		e.EventID = fmt.Sprintf("%s%d", ev, i)
		if err := store.InTx(ctx, func(tx Tx) error {
			_, err := CountBits(tx, ch, e)
			return err
		}); err != nil {
			t.Fatalf("count %+v: %v", e, err)
		}
	}

	active, found, err := store.GetActive(ctx, ch)
	if err != nil || !found || active.ID != g.ID || active.Current != 320 {
		t.Fatalf("active = %+v, %v, %v; want current 320", active, found, err)
	}
	top, err := store.TopContributors(ctx, g.ID, ChatTopContributors)
	if err != nil {
		t.Fatal(err)
	}
	want := []Contributor{
		{ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 150},
		{ChatterTwitchID: AnonymousChatterID, ChatterLogin: "", Bits: 90, Anonymous: true},
		{ChatterTwitchID: "u2", ChatterLogin: "bob", Bits: 80},
	}
	if fmt.Sprint(top) != fmt.Sprint(want) {
		t.Fatalf("top = %+v, want %+v", top, want)
	}
	var sum int64
	names := make([]string, 0, len(top))
	for _, c := range top {
		sum += c.Bits
		names = append(names, c.DisplayName())
	}
	if sum != active.Current {
		t.Fatalf("contributor sum %d != goal current %d", sum, active.Current)
	}
	if fmt.Sprint(names) != "[alice Anonymous bob]" {
		t.Fatalf("display names = %v", names)
	}
}

// TestIntegrationBitsGoalCountBitsAndDisplay covers the B2 additions: CountBits
// inside a transaction (Tx.GetActive + AddContribution, namespaced ids,
// anonymous pooling) and GetDisplay (active, else a recent unlock).
func TestIntegrationBitsGoalCountBitsAndDisplay(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	ev := "it_bitsgoal_count_" + testTag() + "_"
	ctx := context.Background()
	store := NewStore(sess)
	window := func() time.Time { return time.Now().Add(-10 * time.Minute) }

	count := func(e BitsEvent) AddResult {
		t.Helper()
		var res AddResult
		if err := store.InTx(ctx, func(tx Tx) error {
			var err error
			res, err = CountBits(tx, ch, e)
			return err
		}); err != nil {
			t.Fatalf("count %+v: %v", e, err)
		}
		return res
	}

	// No goal: nothing counted, nothing shown.
	if r := count(BitsEvent{Source: SourceCheer, EventID: ev + "0", ChatterTwitchID: "u1", Bits: 10}); r.Counted {
		t.Fatalf("no goal counted: %+v", r)
	}
	if _, found, err := store.GetDisplay(ctx, ch, window()); err != nil || found {
		t.Fatalf("display with no goal: found=%v err=%v", found, err)
	}

	g, err := store.CreateGoal(ctx, ch, "Count", 100, "fx")
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := store.GetDisplay(ctx, ch, window()); err != nil || !found || got.ID != g.ID {
		t.Fatalf("display active = %+v, %v, %v", got, found, err)
	}

	// The same raw id from two sources counts twice: ids are namespaced.
	if r := count(BitsEvent{Source: SourceCheer, EventID: ev + "dup", ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 30}); !r.Counted || r.Goal.Current != 30 {
		t.Fatalf("cheer = %+v", r)
	}
	if r := count(BitsEvent{Source: SourceExtension, EventID: ev + "dup", ChatterTwitchID: "u2", Bits: 20}); !r.Counted || r.Goal.Current != 50 {
		t.Fatalf("extension with the same raw id = %+v", r)
	}
	// Replay: no double count.
	if r := count(BitsEvent{Source: SourceCheer, EventID: ev + "dup", ChatterTwitchID: "u1", Bits: 30}); r.Counted || r.Goal.Current != 50 {
		t.Fatalf("replay = %+v", r)
	}
	// Anonymous pools under AnonymousChatterID and unlocks the goal.
	r := count(BitsEvent{Source: SourceCheer, EventID: ev + "anon", Bits: 60})
	if !r.Counted || !r.JustUnlocked || r.Goal.Status != StatusUnlocked {
		t.Fatalf("anonymous unlock = %+v", r)
	}
	top, err := store.TopContributors(ctx, g.ID, 5)
	if err != nil || len(top) != 3 || top[0].ChatterTwitchID != AnonymousChatterID || top[0].ChatterLogin != "" ||
		!top[0].Anonymous || top[0].DisplayName() != AnonymousDisplayName {
		t.Fatalf("top = %+v, %v", top, err)
	}

	// Recently unlocked is shown; outside the window it is not.
	if got, found, err := store.GetDisplay(ctx, ch, window()); err != nil || !found || got.ID != g.ID || got.Status != StatusUnlocked {
		t.Fatalf("display recent unlock = %+v, %v, %v", got, found, err)
	}
	if _, found, err := store.GetDisplay(ctx, ch, time.Now().Add(time.Minute)); err != nil || found {
		t.Fatalf("display old unlock: found=%v err=%v", found, err)
	}
	// A new active goal wins over the recent unlock; a cancelled one never shows.
	g2, err := store.CreateGoal(ctx, ch, "Next", 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.GetDisplay(ctx, ch, window()); got.ID != g2.ID {
		t.Fatalf("display prefers active: got %d, want %d", got.ID, g2.ID)
	}
	if _, err := store.Cancel(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.GetDisplay(ctx, ch, window()); got.ID != g.ID {
		t.Fatalf("display after cancel: got %d, want the recent unlock %d", got.ID, g.ID)
	}
}

// TestIntegrationCountBitsRespectsSwitch turns the channel's !goal override
// off and on: Bits sent while it is off don't count, and progress is kept.
func TestIntegrationCountBitsRespectsSwitch(t *testing.T) {
	sess := integrationSession(t)
	ch := uniqueChannels(t, sess, 1)[0]
	store := NewStore(sess)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.channel_command_settings WHERE channel_twitch_id = $1`, ch)
	})
	if _, err := store.CreateGoal(ctx, ch, "Chaos", 1000, "chaos"); err != nil {
		t.Fatal(err)
	}

	for i, step := range []struct {
		enabled any // nil: no override saved
		want    int64
	}{{nil, 100}, {false, 100}, {true, 200}} {
		if step.enabled != nil {
			if _, err := sess.SQL().ExecContext(ctx, `
				INSERT INTO nivek.channel_command_settings (channel_twitch_id, command_id, enabled)
				SELECT $1::varchar, id, $2::boolean FROM nivek.command WHERE scope = 'global' AND trigger = '!goal'
				ON CONFLICT (channel_twitch_id, command_id) DO UPDATE SET enabled = EXCLUDED.enabled`, ch, step.enabled); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.InTx(ctx, func(tx Tx) error {
			_, err := CountBits(tx, ch, BitsEvent{Source: SourceCheer, EventID: fmt.Sprintf("%s-%d", ch, i), ChatterTwitchID: "42", Bits: 100})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		goal, found, err := store.GetActive(ctx, ch)
		if err != nil || !found || goal.Current != step.want {
			t.Fatalf("switch %v: goal = %+v found=%v err=%v, want current %d", step.enabled, goal, found, err, step.want)
		}
	}
}
