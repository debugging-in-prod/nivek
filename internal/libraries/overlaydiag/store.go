package overlaydiag

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/upper/db/v4"
)

// Store is the database side of diagnostics uploads. dbStore implements it
// over Postgres; unit tests substitute an in-memory fake.
type Store interface {
	// InTx runs fn inside one transaction; fn's Tx calls commit or roll back
	// together. fn may be re-run if the driver retries, so it keeps no state
	// across calls.
	InTx(ctx context.Context, fn func(tx Tx) error) error
	// PruneBefore deletes every upload received before cutoff and returns how
	// many rows went.
	PruneBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// Tx is the set of operations available inside one upload transaction.
type Tx interface {
	// LockDevice row-locks the overlay device until the transaction ends, so
	// one device's uploads serialise (the rate-limit count cannot race).
	// active is false when the device does not exist or has been revoked.
	LockDevice(deviceID int) (active bool, err error)
	// CountSince returns how many uploads the device made after since,
	// and the oldest of their received_at times (zero when count is 0).
	CountSince(deviceID int, since time.Time) (count int, oldest time.Time, err error)
	// Insert stores one upload and returns its id.
	Insert(d Diagnostic) (int64, error)
	// TrimDevice deletes all but the device's newest keep uploads.
	TrimDevice(deviceID int, keep int) (int64, error)
	// PruneBefore deletes every upload (any device) received before cutoff.
	PruneBefore(cutoff time.Time) (int64, error)
}

type dbStore struct {
	sess db.Session
}

// NewStore wraps a database session.
func NewStore(sess db.Session) Store {
	return &dbStore{sess: sess}
}

const pruneBeforeQuery = `DELETE FROM nivek.overlay_diagnostic WHERE received_at < $1`

func (s *dbStore) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.sess.SQL().ExecContext(ctx, pruneBeforeQuery, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune overlay diagnostics: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *dbStore) InTx(ctx context.Context, fn func(tx Tx) error) error {
	return s.sess.TxContext(ctx, func(sess db.Session) error {
		return fn(&dbTx{ctx: ctx, sess: sess})
	}, nil)
}

type dbTx struct {
	ctx  context.Context
	sess db.Session
}

func (t *dbTx) LockDevice(deviceID int) (bool, error) {
	const q = `
		SELECT id
		  FROM nivek.overlay_device
		 WHERE id = $1 AND revoked_at IS NULL
		   FOR UPDATE`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q, deviceID)
	if err != nil {
		return false, fmt.Errorf("lock overlay device %d: %w", deviceID, err)
	}
	var id int
	if err := row.Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("lock overlay device %d: %w", deviceID, err)
	}
	return true, nil
}

func (t *dbTx) CountSince(deviceID int, since time.Time) (int, time.Time, error) {
	const q = `
		SELECT COUNT(*), MIN(received_at)
		  FROM nivek.overlay_diagnostic
		 WHERE device_id = $1 AND received_at > $2`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q, deviceID, since)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("count overlay diagnostics %d: %w", deviceID, err)
	}
	var n int
	var oldest sql.NullTime
	if err := row.Scan(&n, &oldest); err != nil {
		return 0, time.Time{}, fmt.Errorf("count overlay diagnostics %d: %w", deviceID, err)
	}
	return n, oldest.Time, nil
}

func (t *dbTx) Insert(d Diagnostic) (int64, error) {
	const q = `
		INSERT INTO nivek.overlay_diagnostic
		       (device_id, overlay_version, os, godot_version, upload_trigger, client_sent_at, logs, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q,
		d.DeviceId, d.OverlayVersion, d.OS, d.GodotVersion, d.UploadTrigger, d.ClientSentAt, d.Logs, d.ReceivedAt)
	if err != nil {
		return 0, fmt.Errorf("insert overlay diagnostic %d: %w", d.DeviceId, err)
	}
	var id int64
	if err := row.Scan(&id); err != nil {
		return 0, fmt.Errorf("insert overlay diagnostic %d: %w", d.DeviceId, err)
	}
	return id, nil
}

func (t *dbTx) TrimDevice(deviceID int, keep int) (int64, error) {
	const q = `
		DELETE FROM nivek.overlay_diagnostic
		 WHERE device_id = $1
		   AND id NOT IN (
		       SELECT id FROM nivek.overlay_diagnostic
		        WHERE device_id = $1
		        ORDER BY received_at DESC, id DESC
		        LIMIT $2)`
	res, err := t.sess.SQL().ExecContext(t.ctx, q, deviceID, keep)
	if err != nil {
		return 0, fmt.Errorf("trim overlay diagnostics %d: %w", deviceID, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (t *dbTx) PruneBefore(cutoff time.Time) (int64, error) {
	res, err := t.sess.SQL().ExecContext(t.ctx, pruneBeforeQuery, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune overlay diagnostics: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
