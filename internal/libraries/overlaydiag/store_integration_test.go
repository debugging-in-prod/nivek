//go:build integration

// Runs the diagnostics store SQL against a real Postgres with database/init.sql
// and database/overlay-relay.sql applied: the CI "db-migrations" job. Uses the
// same POSTGRES_* env vars and connection path as core-api.
//
//	go test -tags integration ./internal/libraries/overlaydiag/ -run Integration
package overlaydiag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

func TestIntegrationDiagnosticsStore(t *testing.T) {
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
	twitchID, login := "96"+tag, "it_diag_"+tag
	var userID int
	row, err := sess.SQL().QueryRowContext(ctx,
		`INSERT INTO nivek.users (twitch_id, twitch_login, twitch_display_name) VALUES ($1, $2, $2) RETURNING id`, twitchID, login)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Scan(&userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// overlay_device and overlay_diagnostic rows cascade with the user.
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE id = $1`, userID)
	})
	newDevice := func(hashSuffix string, revoked bool) int {
		t.Helper()
		var id int
		q := `INSERT INTO nivek.overlay_device (user_id, token_hash, revoked_at) VALUES ($1, $2, CASE WHEN $3 THEN NOW() END) RETURNING id`
		hash := fmt.Sprintf("%064s", tag+hashSuffix)
		r, err := sess.SQL().QueryRowContext(ctx, q, userID, hash, revoked)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	device := newDevice("a", false)
	revoked := newDevice("b", true)

	store := NewStore(sess)
	now := time.Now().UTC().Truncate(time.Microsecond)
	countRows := func(deviceID int) int {
		t.Helper()
		var n int
		r, err := sess.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM nivek.overlay_diagnostic WHERE device_id = $1`, deviceID)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("lock reports active and revoked devices", func(t *testing.T) {
		err := store.InTx(ctx, func(tx Tx) error {
			if ok, err := tx.LockDevice(device); err != nil || !ok {
				return fmt.Errorf("active device: ok=%v err=%v", ok, err)
			}
			if ok, err := tx.LockDevice(revoked); err != nil || ok {
				return fmt.Errorf("revoked device: ok=%v err=%v", ok, err)
			}
			if ok, err := tx.LockDevice(-1); err != nil || ok {
				return fmt.Errorf("missing device: ok=%v err=%v", ok, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("insert count trim prune", func(t *testing.T) {
		sent := now.Add(-time.Minute)
		err := store.InTx(ctx, func(tx Tx) error {
			// Three uploads: one expired, one outside the rate window, one now.
			for _, at := range []time.Time{now.Add(-Retention - time.Hour), now.Add(-2 * time.Hour), now} {
				if _, err := tx.Insert(Diagnostic{DeviceId: device, OverlayVersion: "0.9.1", OS: "Linux", ClientSentAt: &sent, Logs: "x", ReceivedAt: at}); err != nil {
					return err
				}
			}
			n, oldest, err := tx.CountSince(device, now.Add(-RateWindow))
			if err != nil {
				return err
			}
			if n != 1 || !oldest.Equal(now) {
				return fmt.Errorf("CountSince = %d, %v; want 1, %v", n, oldest, now)
			}
			pruned, err := tx.PruneBefore(now.Add(-Retention))
			if err != nil {
				return err
			}
			if pruned != 1 {
				return fmt.Errorf("pruned %d, want 1", pruned)
			}
			trimmed, err := tx.TrimDevice(device, 1)
			if err != nil {
				return err
			}
			if trimmed != 1 {
				return fmt.Errorf("trimmed %d, want 1", trimmed)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var logs string
		var receivedAt time.Time
		r, err := sess.SQL().QueryRowContext(ctx, `SELECT logs, received_at FROM nivek.overlay_diagnostic WHERE device_id = $1`, device)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Scan(&logs, &receivedAt); err != nil {
			t.Fatal(err)
		}
		if !receivedAt.Equal(now) || logs != "x" {
			t.Errorf("kept row received_at=%v logs=%q, want the newest", receivedAt, logs)
		}
	})

	t.Run("error in fn rolls back", func(t *testing.T) {
		before := countRows(device)
		err := store.InTx(ctx, func(tx Tx) error {
			if _, err := tx.Insert(Diagnostic{DeviceId: device, Logs: "rolled back", ReceivedAt: now}); err != nil {
				return err
			}
			return &RateLimitError{RetryAfter: time.Minute}
		})
		var rerr *RateLimitError
		if !errors.As(err, &rerr) {
			t.Fatalf("err = %v, want the RateLimitError back", err)
		}
		if got := countRows(device); got != before {
			t.Errorf("rows %d -> %d after rollback", before, got)
		}
	})

	t.Run("service end to end", func(t *testing.T) {
		svc := newService(store, func() time.Time { return now.Add(time.Second) })
		rec, err := svc.Submit(ctx, device, Upload{Logs: "hello rsov_abc oauth:def"})
		if err != nil {
			t.Fatal(err)
		}
		var logs string
		r, err := sess.SQL().QueryRowContext(ctx, `SELECT logs FROM nivek.overlay_diagnostic WHERE id = $1`, rec.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Scan(&logs); err != nil {
			t.Fatal(err)
		}
		if logs != "hello rsov_[REDACTED] oauth:[REDACTED]" {
			t.Errorf("stored logs = %q", logs)
		}
		if _, err := svc.Submit(ctx, revoked, Upload{Logs: "x"}); !errors.Is(err, ErrDeviceInactive) {
			t.Errorf("revoked device: err = %v", err)
		}
	})

	t.Run("deleting the device cascades", func(t *testing.T) {
		if _, err := sess.SQL().ExecContext(ctx, `DELETE FROM nivek.overlay_device WHERE id = $1`, device); err != nil {
			t.Fatal(err)
		}
		if got := countRows(device); got != 0 {
			t.Errorf("%d rows left after device delete", got)
		}
	})
}
