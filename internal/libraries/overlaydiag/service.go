package overlaydiag

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// ErrRateLimited is wrapped by RateLimitError.
var ErrRateLimited = errors.New("diagnostics upload rate limit reached")

// ErrDeviceInactive means the device was revoked (or deleted) between token
// authentication and the insert. Callers treat it like a bad token.
var ErrDeviceInactive = errors.New("overlay device not active")

// RateLimitError says when the device may upload again.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s (retry after %s)", ErrRateLimited, e.RetryAfter)
}
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

// NivekOverlayDiagService stores overlay diagnostics uploads.
type NivekOverlayDiagService interface {
	// Submit validates and redacts an upload from an authenticated device,
	// enforces the per-device rate limit, stores it, and applies retention
	// (per-device row cap, then the global age cutoff), all in one
	// transaction. Errors: a *ValidationError (ErrInvalidUpload), a
	// *RateLimitError (ErrRateLimited), ErrDeviceInactive, or a storage error.
	Submit(ctx context.Context, deviceID int, up Upload) (Receipt, error)
	// PruneExpired deletes every upload older than Retention.
	PruneExpired(ctx context.Context) (int64, error)
}

type nivekOverlayDiagServiceImpl struct {
	store Store
	now   func() time.Time
}

// NewService builds the production service over Postgres.
func NewService(svc nivek.NivekService) NivekOverlayDiagService {
	return newService(NewStore(svc.Postgres().GetDefaultConnection()), time.Now)
}

// newService is the injectable constructor used by tests.
func newService(store Store, now func() time.Time) *nivekOverlayDiagServiceImpl {
	return &nivekOverlayDiagServiceImpl{store: store, now: now}
}

func (s *nivekOverlayDiagServiceImpl) Submit(ctx context.Context, deviceID int, up Upload) (Receipt, error) {
	row, err := Normalize(up)
	if err != nil {
		return Receipt{}, err
	}
	now := s.now().UTC()
	row.DeviceId = deviceID
	row.ReceivedAt = now

	var id int64
	err = s.store.InTx(ctx, func(tx Tx) error {
		active, err := tx.LockDevice(deviceID)
		if err != nil {
			return err
		}
		if !active {
			return ErrDeviceInactive
		}
		count, oldest, err := tx.CountSince(deviceID, now.Add(-RateWindow))
		if err != nil {
			return err
		}
		if count >= UploadsPerWindow {
			retry := oldest.Add(RateWindow).Sub(now)
			if retry < time.Second {
				retry = time.Second
			}
			return &RateLimitError{RetryAfter: retry}
		}
		if id, err = tx.Insert(row); err != nil {
			return err
		}
		if _, err := tx.TrimDevice(deviceID, MaxRowsPerDevice); err != nil {
			return err
		}
		_, err = tx.PruneBefore(now.Add(-Retention))
		return err
	})
	if err != nil {
		return Receipt{}, fmt.Errorf("submit overlay diagnostics [device %d]: %w", deviceID, err)
	}
	return Receipt{Id: id, ReceivedAt: now}, nil
}

func (s *nivekOverlayDiagServiceImpl) PruneExpired(ctx context.Context) (int64, error) {
	return s.store.PruneBefore(ctx, s.now().UTC().Add(-Retention))
}
