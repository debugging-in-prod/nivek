package activity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/upper/db/v4"
)

// Store is the database side of the activity switches.
type Store interface {
	// AutoShoutEnabled is the saved AutoShout switch, true when none is saved.
	AutoShoutEnabled(ctx context.Context, channelTwitchID string) (bool, error)
	SetAutoShoutEnabled(ctx context.Context, channelTwitchID string, enabled bool) error
	// CommandOverrides returns the channel's saved enabled overrides of global
	// commands, by trigger. Commands that inherit the default are left out.
	CommandOverrides(ctx context.Context, channelTwitchID string) (map[string]bool, error)
	// SetCommandEnabled saves only the enabled override of a global command,
	// keeping any min_role / cooldown_secs override. found is false when there
	// is no such global command.
	SetCommandEnabled(ctx context.Context, channelTwitchID, trigger string, enabled bool) (found bool, err error)
}

type dbStore struct {
	sess db.Session
}

// NewStore wraps a database session.
func NewStore(sess db.Session) Store {
	return &dbStore{sess: sess}
}

func (s *dbStore) AutoShoutEnabled(ctx context.Context, channelTwitchID string) (bool, error) {
	const q = `
		SELECT autoshout_enabled
		  FROM nivek.channel_activity_settings
		 WHERE channel_twitch_id = $1`
	return queryEnabled(ctx, s.sess, q, channelTwitchID)
}

func (s *dbStore) SetAutoShoutEnabled(ctx context.Context, channelTwitchID string, enabled bool) error {
	const q = `
		INSERT INTO nivek.channel_activity_settings (channel_twitch_id, autoshout_enabled, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (channel_twitch_id) DO UPDATE
		SET autoshout_enabled = EXCLUDED.autoshout_enabled,
		    updated_at = now()`
	if _, err := s.sess.SQL().ExecContext(ctx, q, channelTwitchID, enabled); err != nil {
		return fmt.Errorf("save autoshout switch for %s: %w", channelTwitchID, err)
	}
	return nil
}

func (s *dbStore) CommandOverrides(ctx context.Context, channelTwitchID string) (map[string]bool, error) {
	const q = `
		SELECT c.trigger, s.enabled
		  FROM nivek.channel_command_settings s
		  JOIN nivek.command c ON c.id = s.command_id
		 WHERE s.channel_twitch_id = $1
		   AND s.enabled IS NOT NULL
		   AND c.scope = 'global'`
	rows, err := s.sess.SQL().QueryContext(ctx, q, channelTwitchID)
	if err != nil {
		return nil, fmt.Errorf("list command overrides for %s: %w", channelTwitchID, err)
	}
	defer rows.Close()

	out := map[string]bool{}
	for rows.Next() {
		var trigger string
		var enabled bool
		if err := rows.Scan(&trigger, &enabled); err != nil {
			return nil, fmt.Errorf("scan command override for %s: %w", channelTwitchID, err)
		}
		out[trigger] = enabled
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate command overrides for %s: %w", channelTwitchID, err)
	}
	return out, nil
}

func (s *dbStore) SetCommandEnabled(ctx context.Context, channelTwitchID, trigger string, enabled bool) (bool, error) {
	const q = `
		INSERT INTO nivek.channel_command_settings (channel_twitch_id, command_id, enabled, updated_at)
		SELECT $1::varchar, c.id, $3::boolean, now()
		  FROM nivek.command c
		 WHERE c.scope = 'global' AND c.trigger = $2
		ON CONFLICT (channel_twitch_id, command_id) DO UPDATE
		SET enabled = EXCLUDED.enabled,
		    updated_at = now()`
	res, err := s.sess.SQL().ExecContext(ctx, q, channelTwitchID, trigger, enabled)
	if err != nil {
		return false, fmt.Errorf("save %s switch for %s: %w", trigger, channelTwitchID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("save %s switch for %s: %w", trigger, channelTwitchID, err)
	}
	return n > 0, nil
}

// CommandEnabled reports whether a command-driven activity is on in a channel.
// It takes a session so a caller can read the switch inside its own
// transaction (Bits counting does).
func CommandEnabled(ctx context.Context, sess db.Session, channelTwitchID string, key Key) (bool, error) {
	trigger, ok := Trigger(key)
	if !ok {
		return false, fmt.Errorf("%w: %s has no command", ErrUnknown, key)
	}
	const q = `
		SELECT COALESCE(s.enabled, TRUE)
		  FROM nivek.channel_command_settings s
		  JOIN nivek.command c ON c.id = s.command_id
		 WHERE s.channel_twitch_id = $1
		   AND c.scope = 'global'
		   AND c.trigger = $2`
	return queryEnabled(ctx, sess, q, channelTwitchID, trigger)
}

// queryEnabled runs a query for one boolean; no row means on.
func queryEnabled(ctx context.Context, sess db.Session, q string, args ...any) (bool, error) {
	row, err := sess.SQL().QueryRowContext(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("read activity switch: %w", err)
	}
	var enabled bool
	if err := row.Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, fmt.Errorf("read activity switch: %w", err)
	}
	return enabled, nil
}
