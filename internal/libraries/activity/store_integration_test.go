//go:build integration

// Runs the activity switches against a real Postgres with database/init.sql
// (and the prod-apply files) applied: the CI "db-migrations" job.
//
//	go test -tags integration ./internal/libraries/activity/ -run Integration
package activity

import (
	"context"
	"fmt"
	"io"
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

func TestIntegrationActivitySwitches(t *testing.T) {
	sess := integrationSession(t)
	ctx := context.Background()
	stamp := time.Now().UnixNano() % 1_000_000_000
	ch := fmt.Sprint(stamp) // numeric: auto_shout.twitch_id is an integer
	login := "it_act_" + ch

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sess.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	scan := func(dest []any, q string, args ...any) {
		t.Helper()
		row, err := sess.SQL().QueryRowContext(ctx, q, args...)
		if err == nil {
			err = row.Scan(dest...)
		}
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM nivek.channel_command_settings WHERE channel_twitch_id = $1`,
			`DELETE FROM nivek.channel_activity_settings WHERE channel_twitch_id = $1`,
			`DELETE FROM nivek.bits_goal WHERE channel_twitch_id = $1`,
			`DELETE FROM nivek.auto_shout WHERE twitch_id = $1::integer`,
		} {
			_, _ = sess.SQL().ExecContext(ctx, q, ch)
		}
		for _, table := range []string{"nivek.fish_score", "nivek.stalk", "dad_response"} {
			_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM `+table+` WHERE channelname = $1`, login)
		}
	})

	// The data each switch must leave alone, plus a customised !fish.
	exec(`INSERT INTO nivek.auto_shout (chattername, shout_count, twitch_id) VALUES ('pal', 3, $1)`, stamp)
	exec(`INSERT INTO dad_response (channelname, response) VALUES ($1, 'hi hungry')`, login)
	exec(`INSERT INTO nivek.fish_score (channelname, chattername, score) VALUES ($1, 'pal', 42)`, login)
	exec(`INSERT INTO nivek.stalk (channelname, target_login, last_message) VALUES ($1, 'stan', 'hey')`, login)
	exec(`INSERT INTO nivek.bits_goal (channel_twitch_id, title, target, current) VALUES ($1, 'Chaos', 500, 120)`, ch)
	exec(`INSERT INTO nivek.channel_command_settings (channel_twitch_id, command_id, min_role, cooldown_secs)
	      SELECT $1::varchar, id, 'sub', 30 FROM nivek.command WHERE scope = 'global' AND trigger = '!fish'`, ch)

	svc := NewServiceWithStore(NewStore(sess))
	expect := func(want bool) {
		t.Helper()
		states, err := svc.List(ctx, ch)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range allKeys {
			if on, ok := states[key]; !ok || on != want {
				t.Errorf("%s = %v (present %v), want %v", key, on, ok, want)
			}
		}
		if on, err := CommandEnabled(ctx, sess, ch, BitsGoal); err != nil || on != want {
			t.Errorf("CommandEnabled(goal) = %v, %v, want %v", on, err, want)
		}
	}

	expect(true) // nothing saved (and an override that leaves enabled NULL)
	for _, enabled := range []bool{false, true, false} {
		for _, key := range allKeys {
			if err := svc.Set(ctx, ch, key, enabled); err != nil {
				t.Fatalf("set %s: %v", key, err)
			}
		}
		expect(enabled)
	}

	var role string
	var cooldown int
	scan([]any{&role, &cooldown}, `SELECT s.min_role, s.cooldown_secs FROM nivek.channel_command_settings s
	      JOIN nivek.command c ON c.id = s.command_id WHERE s.channel_twitch_id = $1 AND c.trigger = '!fish'`, ch)
	if role != "sub" || cooldown != 30 {
		t.Errorf("!fish override became %s/%d, want sub/30", role, cooldown)
	}

	var shouts, dads, score, current int
	var target, status string
	scan([]any{&shouts}, `SELECT shout_count FROM nivek.auto_shout WHERE twitch_id = $1`, stamp)
	scan([]any{&dads}, `SELECT COUNT(*) FROM dad_response WHERE channelname = $1`, login)
	scan([]any{&score}, `SELECT score FROM nivek.fish_score WHERE channelname = $1`, login)
	scan([]any{&target}, `SELECT target_login FROM nivek.stalk WHERE channelname = $1`, login)
	scan([]any{&current, &status}, `SELECT current, status FROM nivek.bits_goal WHERE channel_twitch_id = $1`, ch)
	if shouts != 3 || dads != 1 || score != 42 || target != "stan" || current != 120 || status != "active" {
		t.Errorf("saved data changed: shouts=%d dads=%d score=%d stalk=%s goal=%d/%s", shouts, dads, score, target, current, status)
	}
}
