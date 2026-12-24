//go:build integration

package overlaytwitch

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// TestIntegrationStore runs dbStore against a real Postgres (the CI
// "db-migrations" job).
func TestIntegrationStore(t *testing.T) {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection])
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()
	twitchID := "97" + fmt.Sprint(time.Now().UnixNano()%1_000_000_000)
	row, err := sess.SQL().QueryRowContext(ctx,
		`INSERT INTO nivek.users (twitch_id, twitch_login) VALUES ($1, $2) RETURNING id`, twitchID, "it_"+twitchID)
	if err != nil {
		t.Fatal(err)
	}
	var userID int
	if err := row.Scan(&userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE id = $1`, userID) })

	store := NewStore(sess)
	if _, found, err := store.Get(ctx, userID); found || err != nil {
		t.Fatalf("before any sign-in: found=%v err=%v", found, err)
	}
	expires := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	check := func(step, access string) {
		t.Helper()
		got, found, err := store.Get(ctx, userID)
		if err != nil || !found || got.AccessToken != access || got.RefreshToken != "r-"+access ||
			got.TwitchUserID != twitchID || got.Scopes != "a b" || !got.ExpiresAt.Equal(expires) {
			t.Fatalf("%s: %+v found=%v err=%v", step, got, found, err)
		}
	}
	token := func(access string) StoredToken {
		return StoredToken{UserID: userID, TwitchUserID: twitchID, AccessToken: access, RefreshToken: "r-" + access, Scopes: "a b", ExpiresAt: expires}
	}
	for _, access := range []string{"one", "two"} {
		if err := store.Put(ctx, token(access)); err != nil {
			t.Fatal(err)
		}
		check("put", access)
	}
	if swapped, err := store.Swap(ctx, "one", token("late")); swapped || err != nil {
		t.Fatalf("stale swap: %v %v", swapped, err)
	}
	check("stale swap", "two")
	if swapped, err := store.Swap(ctx, "two", token("three")); !swapped || err != nil {
		t.Fatalf("swap: %v %v", swapped, err)
	}
	check("swap", "three")

	if _, err := sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.Get(ctx, userID); found || err != nil {
		t.Fatalf("token outlived its user: found=%v err=%v", found, err)
	}
}
