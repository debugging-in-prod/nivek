package slots

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/upper/db/v4"
)

// Store is the database side of the currency. dbStore implements it over
// Postgres; unit tests substitute an in-memory fake so the spin rules (outcome,
// payout math, insufficient funds, lazy grant) are testable without a DB.
type Store interface {
	// LoadSettings returns the channel's stored settings row; found is false
	// when the channel has none (the normal case: defaults apply).
	LoadSettings(ctx context.Context, channelTwitchID string) (row Settings, found bool, err error)
	// LoadChannelPointsSettings returns the channel-points columns of the
	// settings row (see channel_points.go). It is a separate query so !slots,
	// !balance and !refill never select those columns.
	LoadChannelPointsSettings(ctx context.Context, channelTwitchID string) (row ChannelPointsSettings, found bool, err error)
	// InTx runs fn inside one transaction. fn's Tx calls all commit or roll
	// back together. fn may be re-run if the driver retries the transaction,
	// so it must not keep state across calls.
	InTx(ctx context.Context, fn func(tx Tx) error) error
}

// Tx is the set of balance operations available inside one transaction.
type Tx interface {
	// EnsureBalance creates the (channel, chatter) row holding start if it does
	// not exist. inserted reports whether this call created it.
	EnsureBalance(channelTwitchID, chatterTwitchID, chatterLogin string, start int64) (inserted bool, err error)
	// LockBalance reads the balance and holds a row lock until the transaction
	// ends, so concurrent spins by one chatter serialise.
	LockBalance(channelTwitchID, chatterTwitchID string) (int64, error)
	// SetBalance writes a new balance (and refreshes the stored login when
	// non-empty).
	SetBalance(channelTwitchID, chatterTwitchID, chatterLogin string, balance int64) error
	// AppendLedger records one audit row.
	AppendLedger(e LedgerEntry) error
	// AppendRedemptionLedger records one audit row carrying e.RedemptionID
	// unless a row for (channel, redemption id) already exists. inserted is
	// false for such a duplicate, and then nothing was written.
	AppendRedemptionLedger(e LedgerEntry) (inserted bool, err error)
}

type dbStore struct {
	sess db.Session
}

// NewStore wraps a database session.
func NewStore(sess db.Session) Store {
	return &dbStore{sess: sess}
}

func (s *dbStore) LoadSettings(ctx context.Context, channelTwitchID string) (Settings, bool, error) {
	const q = `
		SELECT unit_name, start_balance, slots_bet, slots_odds, slots_payout, slots_enabled
		  FROM nivek.channel_currency_settings
		 WHERE channel_twitch_id = $1`
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID)
	if err != nil {
		return Settings{}, false, fmt.Errorf("load currency settings %s: %w", channelTwitchID, err)
	}
	var out Settings
	if err := row.Scan(&out.UnitName, &out.StartBalance, &out.SlotsBet, &out.SlotsOdds, &out.SlotsPayout, &out.SlotsEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Settings{}, false, nil
		}
		return Settings{}, false, fmt.Errorf("load currency settings %s: %w", channelTwitchID, err)
	}
	return out, true, nil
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

func (t *dbTx) EnsureBalance(channelTwitchID, chatterTwitchID, chatterLogin string, start int64) (bool, error) {
	// ON CONFLICT DO NOTHING + RETURNING yields a row only when this statement
	// inserted. A concurrent first spin by the same chatter blocks on the
	// unique index until the other transaction commits, then does nothing, so
	// the start grant is given exactly once.
	const q = `
		INSERT INTO nivek.channel_currency_balance (channel_twitch_id, chatter_twitch_id, chatter_login, balance)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (channel_twitch_id, chatter_twitch_id) DO NOTHING
		RETURNING balance`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q, channelTwitchID, chatterTwitchID, chatterLogin, start)
	if err != nil {
		return false, fmt.Errorf("ensure balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	var bal int64
	if err := row.Scan(&bal); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("ensure balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return true, nil
}

func (t *dbTx) LockBalance(channelTwitchID, chatterTwitchID string) (int64, error) {
	const q = `
		SELECT balance
		  FROM nivek.channel_currency_balance
		 WHERE channel_twitch_id = $1 AND chatter_twitch_id = $2
		   FOR UPDATE`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q, channelTwitchID, chatterTwitchID)
	if err != nil {
		return 0, fmt.Errorf("lock balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	var bal int64
	if err := row.Scan(&bal); err != nil {
		return 0, fmt.Errorf("lock balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return bal, nil
}

func (t *dbTx) SetBalance(channelTwitchID, chatterTwitchID, chatterLogin string, balance int64) error {
	const q = `
		UPDATE nivek.channel_currency_balance
		   SET balance = $3,
		       chatter_login = COALESCE(NULLIF($4::text, ''), chatter_login),
		       updated_at = now()
		 WHERE channel_twitch_id = $1 AND chatter_twitch_id = $2`
	if _, err := t.sess.SQL().ExecContext(t.ctx, q, channelTwitchID, chatterTwitchID, balance, chatterLogin); err != nil {
		return fmt.Errorf("set balance %s/%s: %w", channelTwitchID, chatterTwitchID, err)
	}
	return nil
}

func (t *dbTx) AppendLedger(e LedgerEntry) error {
	const q = `
		INSERT INTO nivek.channel_currency_ledger
		       (channel_twitch_id, chatter_twitch_id, delta, balance_after, reason, spin_id)
		VALUES ($1, $2, $3, $4, $5, $6)`
	if _, err := t.sess.SQL().ExecContext(t.ctx, q,
		e.ChannelTwitchID, e.ChatterTwitchID, e.Delta, e.BalanceAfter, e.Reason, e.SpinID); err != nil {
		return fmt.Errorf("append ledger %s/%s %s: %w", e.ChannelTwitchID, e.ChatterTwitchID, e.Reason, err)
	}
	return nil
}
