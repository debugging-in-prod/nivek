package overlaytwitch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/upper/db/v4"
)

// StoredToken is one twitch_user_token row. Both token fields are sealed.
type StoredToken struct {
	UserID       int
	TwitchUserID string
	AccessToken  string
	RefreshToken string
	Scopes       string // space-separated
	ExpiresAt    time.Time
}

// Store persists sealed tokens. dbStore implements it over Postgres; tests use
// an in-memory fake.
type Store interface {
	// Get returns a user's token, found=false when they have none.
	Get(ctx context.Context, userID int) (t StoredToken, found bool, err error)
	// Put stores a user's token, replacing any earlier one.
	Put(ctx context.Context, t StoredToken) error
	// Swap replaces a user's token only while the stored sealed access token
	// is still prevAccess. swapped is false when a sign-in replaced it first.
	Swap(ctx context.Context, prevAccess string, t StoredToken) (swapped bool, err error)
}

type dbStore struct{ sess db.Session }

// NewStore wraps a database session.
func NewStore(sess db.Session) Store { return &dbStore{sess: sess} }

func (s *dbStore) Get(ctx context.Context, userID int) (StoredToken, bool, error) {
	const q = `
		SELECT twitch_user_id, access_token, refresh_token, scopes, expires_at
		  FROM ` + TableUserToken + `
		 WHERE user_id = $1`
	row, err := s.sess.SQL().QueryRowContext(ctx, q, userID)
	if err != nil {
		return StoredToken{}, false, fmt.Errorf("load twitch token for user %d: %w", userID, err)
	}
	t := StoredToken{UserID: userID}
	if err := row.Scan(&t.TwitchUserID, &t.AccessToken, &t.RefreshToken, &t.Scopes, &t.ExpiresAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return StoredToken{}, false, nil
		}
		return StoredToken{}, false, fmt.Errorf("load twitch token for user %d: %w", userID, err)
	}
	return t, true, nil
}

func (s *dbStore) Put(ctx context.Context, t StoredToken) error {
	const q = `
		INSERT INTO ` + TableUserToken + `
		       (user_id, twitch_user_id, access_token, refresh_token, scopes, expires_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (user_id) DO UPDATE
		   SET twitch_user_id = EXCLUDED.twitch_user_id,
		       access_token   = EXCLUDED.access_token,
		       refresh_token  = EXCLUDED.refresh_token,
		       scopes         = EXCLUDED.scopes,
		       expires_at     = EXCLUDED.expires_at,
		       updated_at     = now()`
	if _, err := s.sess.SQL().ExecContext(ctx, q,
		t.UserID, t.TwitchUserID, t.AccessToken, t.RefreshToken, t.Scopes, t.ExpiresAt); err != nil {
		return fmt.Errorf("store twitch token for user %d: %w", t.UserID, err)
	}
	return nil
}

func (s *dbStore) Swap(ctx context.Context, prevAccess string, t StoredToken) (bool, error) {
	const q = `
		UPDATE ` + TableUserToken + `
		   SET access_token = $3, refresh_token = $4, scopes = $5, expires_at = $6, updated_at = now()
		 WHERE user_id = $1 AND access_token = $2`
	res, err := s.sess.SQL().ExecContext(ctx, q,
		t.UserID, prevAccess, t.AccessToken, t.RefreshToken, t.Scopes, t.ExpiresAt)
	if err != nil {
		return false, fmt.Errorf("refresh twitch token for user %d: %w", t.UserID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("refresh twitch token for user %d: %w", t.UserID, err)
	}
	return n > 0, nil
}
