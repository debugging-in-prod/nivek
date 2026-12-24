package bitsgoals

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/upper/db/v4"
)

const (
	// pgUniqueViolation is the Postgres SQLSTATE for a unique-constraint
	// violation.
	pgUniqueViolation = "23505"
	// activeGoalIndex is the partial unique index allowing one active goal per
	// channel (database/prod-apply-bits-goals.sql).
	activeGoalIndex = "bits_goal_one_active_uniq"
)

// Store is the database side of Bits goals. dbStore implements it over
// Postgres.
type Store interface {
	// CreateGoal starts a new active goal for the channel. title and effectKey
	// are trimmed. It returns ErrActiveGoalExists when the channel already has
	// an active goal, and an ErrInvalid-wrapped error for bad input.
	CreateGoal(ctx context.Context, channelTwitchID, title string, target int64, effectKey string) (Goal, error)
	// GetActive returns the channel's active goal; found is false when there
	// is none.
	GetActive(ctx context.Context, channelTwitchID string) (goal Goal, found bool, err error)
	// Cancel moves the channel's active goal to cancelled and returns it. It
	// returns ErrNoActiveGoal when there is none; unlocked goals are never
	// touched.
	Cancel(ctx context.Context, channelTwitchID string) (Goal, error)
	// TopContributors returns up to limit chatters by total Bits toward the
	// goal: see dbStore.TopContributors for the order.
	TopContributors(ctx context.Context, goalID int64, limit int) ([]Contributor, error)
	// GetDisplay returns the goal an overlay should draw for the channel: the
	// active goal, else the most recently unlocked goal if it unlocked at or
	// after unlockedSince. found is false when there is neither.
	GetDisplay(ctx context.Context, channelTwitchID string, unlockedSince time.Time) (goal Goal, found bool, err error)
	// InTx runs fn inside one transaction. fn may be re-run if the driver
	// retries the transaction, so it must not keep state across calls.
	InTx(ctx context.Context, fn func(tx Tx) error) error
}

// Tx is the set of goal operations available inside one transaction.
type Tx interface {
	// GetActive is Store.GetActive, read inside the transaction.
	GetActive(channelTwitchID string) (goal Goal, found bool, err error)
	// Enabled reports whether the channel's Bits goal switch is on (package
	// activity). While it is off, Bits don't count.
	Enabled(channelTwitchID string) (bool, error)
	// AddContribution counts c toward goal c.GoalID; see dbTx.AddContribution.
	AddContribution(c Contribution) (AddResult, error)
	// CountedGoal returns the channel's goal, in its current state and any
	// status, that sourceEventID was counted toward; found is false when the
	// event was never counted toward one of the channel's goals. See
	// dbTx.CountedGoal.
	CountedGoal(channelTwitchID, sourceEventID string) (goal Goal, found bool, err error)
	// TopContributor is the first row of Store.TopContributors, read inside
	// the transaction (so it sees contributions added in it); found is false
	// when the goal has no contributions. See dbTx.TopContributor.
	TopContributor(goalID int64) (top Contributor, found bool, err error)
}

type dbStore struct {
	sess db.Session
}

// NewStore wraps a database session.
func NewStore(sess db.Session) Store {
	return &dbStore{sess: sess}
}

// NewTx wraps a session that is already inside a transaction (the sess an
// upper/db TxContext callback receives), so a caller can count a contribution
// in the same transaction as its own writes.
func NewTx(ctx context.Context, sess db.Session) Tx {
	return &dbTx{ctx: ctx, sess: sess}
}

// goalColumns is the column list every goal query returns, in scanGoal order.
const goalColumns = `id, channel_twitch_id, title, target, effect_key, status, current, created_at, unlocked_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanGoal(r rowScanner) (Goal, error) {
	var g Goal
	var unlockedAt sql.NullTime
	if err := r.Scan(&g.ID, &g.ChannelTwitchID, &g.Title, &g.Target, &g.EffectKey,
		&g.Status, &g.Current, &g.CreatedAt, &unlockedAt); err != nil {
		return Goal{}, err
	}
	if unlockedAt.Valid {
		t := unlockedAt.Time
		g.UnlockedAt = &t
	}
	return g, nil
}

// isActiveGoalConflict reports whether err is a unique violation of the
// one-active-goal-per-channel index.
//
// Sessions are opened through pgx's stdlib driver (conman.openPostgresSession),
// so the real error is a *pgconn.PgError; *pq.Error is still accepted in case
// a session is ever opened through lib/pq. If neither type is reachable via
// errors.As (e.g. the driver error was flattened into a string), fall back to
// matching the index name and SQLSTATE in the message.
func isActiveGoalConflict(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == pgUniqueViolation && pgErr.ConstraintName == activeGoalIndex
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == pgUniqueViolation && pqErr.Constraint == activeGoalIndex
	}
	msg := err.Error()
	return strings.Contains(msg, activeGoalIndex) && strings.Contains(msg, "SQLSTATE "+pgUniqueViolation)
}

// CreateGoal relies on the partial unique index rather than a check-then-insert,
// so two concurrent creates for one channel cannot both succeed: the loser's
// unique violation is translated to ErrActiveGoalExists.
func (s *dbStore) CreateGoal(ctx context.Context, channelTwitchID, title string, target int64, effectKey string) (Goal, error) {
	title = strings.TrimSpace(title)
	effectKey = strings.TrimSpace(effectKey)
	if err := validateGoal(channelTwitchID, title, target, effectKey); err != nil {
		return Goal{}, err
	}
	q := `
		INSERT INTO nivek.bits_goal (channel_twitch_id, title, target, effect_key)
		VALUES ($1, $2, $3, $4)
		RETURNING ` + goalColumns
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID, title, target, effectKey)
	if err != nil {
		return Goal{}, s.createErr(channelTwitchID, err)
	}
	g, err := scanGoal(row)
	if err != nil {
		return Goal{}, s.createErr(channelTwitchID, err)
	}
	return g, nil
}

func (s *dbStore) createErr(channelTwitchID string, err error) error {
	if isActiveGoalConflict(err) {
		return fmt.Errorf("create bits goal %s: %w", channelTwitchID, ErrActiveGoalExists)
	}
	return fmt.Errorf("create bits goal %s: %w", channelTwitchID, err)
}

func (s *dbStore) GetActive(ctx context.Context, channelTwitchID string) (Goal, bool, error) {
	return getActive(ctx, s.sess, channelTwitchID)
}

func (t *dbTx) GetActive(channelTwitchID string) (Goal, bool, error) {
	return getActive(t.ctx, t.sess, channelTwitchID)
}

func (t *dbTx) Enabled(channelTwitchID string) (bool, error) {
	return activity.CommandEnabled(t.ctx, t.sess, channelTwitchID, activity.BitsGoal)
}

func getActive(ctx context.Context, sess db.Session, channelTwitchID string) (Goal, bool, error) {
	q := `SELECT ` + goalColumns + `
		  FROM nivek.bits_goal
		 WHERE channel_twitch_id = $1 AND status = 'active'`
	row, err := sess.SQL().QueryRowContext(ctx, q, channelTwitchID)
	if err != nil {
		return Goal{}, false, fmt.Errorf("get active bits goal %s: %w", channelTwitchID, err)
	}
	g, err := scanGoal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Goal{}, false, nil
		}
		return Goal{}, false, fmt.Errorf("get active bits goal %s: %w", channelTwitchID, err)
	}
	return g, true, nil
}

// CountedGoal looks up the goal a contribution key was counted toward,
// restricted to the channel's own goals. A contribution row only exists for
// an event that counted (AddContribution never records one for a non-active
// goal), so found means "already counted", whatever the goal's status is now.
// It lets a replay be told apart from "no active goal" after the goal it
// counted toward unlocked or was cancelled. Read-only; the unique index on
// source_event_id serves it.
func (t *dbTx) CountedGoal(channelTwitchID, sourceEventID string) (Goal, bool, error) {
	q := `SELECT ` + goalColumns + `
		  FROM nivek.bits_goal
		 WHERE channel_twitch_id = $1
		   AND id = (SELECT goal_id
		               FROM nivek.bits_goal_contribution
		              WHERE source_event_id = $2)`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q, channelTwitchID, sourceEventID)
	if err != nil {
		return Goal{}, false, fmt.Errorf("counted bits goal %s/%s: %w", channelTwitchID, sourceEventID, err)
	}
	g, err := scanGoal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Goal{}, false, nil
		}
		return Goal{}, false, fmt.Errorf("counted bits goal %s/%s: %w", channelTwitchID, sourceEventID, err)
	}
	return g, true, nil
}

// Cancel is a single conditional UPDATE: it only ever matches the active row,
// so an unlocked (or already cancelled) goal is never changed. A concurrent
// contribution holding the goal's row lock makes this wait; if that
// contribution unlocks the goal, the re-checked WHERE no longer matches and
// Cancel returns ErrNoActiveGoal.
func (s *dbStore) Cancel(ctx context.Context, channelTwitchID string) (Goal, error) {
	q := `
		UPDATE nivek.bits_goal
		   SET status = 'cancelled'
		 WHERE channel_twitch_id = $1 AND status = 'active'
		RETURNING ` + goalColumns
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID)
	if err != nil {
		return Goal{}, fmt.Errorf("cancel bits goal %s: %w", channelTwitchID, err)
	}
	g, err := scanGoal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Goal{}, fmt.Errorf("cancel bits goal %s: %w", channelTwitchID, ErrNoActiveGoal)
		}
		return Goal{}, fmt.Errorf("cancel bits goal %s: %w", channelTwitchID, err)
	}
	return g, nil
}

// TopContributors sums Bits per chatter for the goal, ordered by total DESC,
// then by earliest first contribution, then chatter_twitch_id ASC, so the
// order is fully deterministic. Tied chatters get consecutive places. The
// login shown is the chatter's most recent one; the pooled anonymous row
// (AnonymousChatterID) comes back with Anonymous set and no login, so callers
// label it with Contributor.DisplayName. Manual adds (ManualChatterID, the
// broadcaster's "!goal add" test Bits, see manual.go) are left out entirely:
// they count toward the goal's current but are nobody's contribution, so they
// never reach the !goal "Top:" list, the dashboard or goal_unlocked's
// top_contributor. Read-only; the
// bits_goal_contribution_goal_idx index serves the filter.
func (s *dbStore) TopContributors(ctx context.Context, goalID int64, limit int) ([]Contributor, error) {
	return topContributors(ctx, s.sess, goalID, limit)
}

// topContributorSavepoint names the savepoint dbTx.TopContributor runs in.
const topContributorSavepoint = "bits_goal_top_contributor"

// TopContributor runs the TopContributors query with limit 1 inside the
// caller's transaction, so it counts contributions added earlier in that
// transaction. The query runs in its own savepoint: in Postgres a failed
// statement aborts the whole transaction, so without it the caller could not
// treat a failed lookup as non-fatal. On a query error the savepoint is rolled
// back and released, and the caller's transaction stays usable; if the
// rollback or release fails (the connection is gone), both errors are
// returned. Read-only.
func (t *dbTx) TopContributor(goalID int64) (Contributor, bool, error) {
	if _, err := t.sess.SQL().ExecContext(t.ctx, "SAVEPOINT "+topContributorSavepoint); err != nil {
		return Contributor{}, false, fmt.Errorf("top bits goal contributor %d: savepoint: %w", goalID, err)
	}
	top, err := topContributors(t.ctx, t.sess, goalID, 1)
	if err != nil {
		if _, rbErr := t.sess.SQL().ExecContext(t.ctx, "ROLLBACK TO SAVEPOINT "+topContributorSavepoint); rbErr != nil {
			return Contributor{}, false, errors.Join(err, fmt.Errorf("rollback top contributor savepoint: %w", rbErr))
		}
		// ROLLBACK TO keeps the savepoint defined; release it so a caller
		// that keeps using the transaction does not accumulate savepoints.
		if _, relErr := t.sess.SQL().ExecContext(t.ctx, "RELEASE SAVEPOINT "+topContributorSavepoint); relErr != nil {
			return Contributor{}, false, errors.Join(err, fmt.Errorf("release top contributor savepoint: %w", relErr))
		}
		return Contributor{}, false, err
	}
	if _, err := t.sess.SQL().ExecContext(t.ctx, "RELEASE SAVEPOINT "+topContributorSavepoint); err != nil {
		return Contributor{}, false, fmt.Errorf("top bits goal contributor %d: release savepoint: %w", goalID, err)
	}
	if len(top) == 0 {
		return Contributor{}, false, nil
	}
	return top[0], true, nil
}

// topContributors is the TopContributors query on sess, a plain session or
// one inside a transaction.
func topContributors(ctx context.Context, sess db.Session, goalID int64, limit int) ([]Contributor, error) {
	if limit <= 0 {
		return []Contributor{}, nil
	}
	const q = `
		SELECT chatter_twitch_id,
		       (array_agg(chatter_login ORDER BY created_at DESC, id DESC))[1],
		       SUM(bits)::BIGINT
		  FROM nivek.bits_goal_contribution
		 WHERE goal_id = $1 AND chatter_twitch_id <> $3
		 GROUP BY chatter_twitch_id
		 ORDER BY SUM(bits) DESC, MIN(created_at) ASC, chatter_twitch_id ASC
		 LIMIT $2`
	rows, err := sess.SQL().QueryContext(ctx, q, goalID, limit, ManualChatterID)
	if err != nil {
		return nil, fmt.Errorf("top bits goal contributors %d: %w", goalID, err)
	}
	defer rows.Close()
	out := make([]Contributor, 0, limit)
	for rows.Next() {
		var (
			chatterID, login string
			bits             int64
		)
		if err := rows.Scan(&chatterID, &login, &bits); err != nil {
			return nil, fmt.Errorf("top bits goal contributors %d: %w", goalID, err)
		}
		out = append(out, newContributor(chatterID, login, bits))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("top bits goal contributors %d: %w", goalID, err)
	}
	return out, nil
}

// GetDisplay prefers the active goal (there is at most one); otherwise the
// newest unlock no older than unlockedSince, so an overlay restarted just after
// an unlock can still draw the full bar. Cancelled goals are never shown.
// Read-only.
func (s *dbStore) GetDisplay(ctx context.Context, channelTwitchID string, unlockedSince time.Time) (Goal, bool, error) {
	q := `SELECT ` + goalColumns + `
		  FROM nivek.bits_goal
		 WHERE channel_twitch_id = $1
		   AND (status = 'active' OR (status = 'unlocked' AND unlocked_at >= $2))
		 ORDER BY (status = 'active') DESC, unlocked_at DESC NULLS LAST, id DESC
		 LIMIT 1`
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID, unlockedSince)
	if err != nil {
		return Goal{}, false, fmt.Errorf("get display bits goal %s: %w", channelTwitchID, err)
	}
	g, err := scanGoal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Goal{}, false, nil
		}
		return Goal{}, false, fmt.Errorf("get display bits goal %s: %w", channelTwitchID, err)
	}
	return g, true, nil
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

// AddContribution counts one Bits event toward a goal, inside the caller's
// transaction:
//
//  1. Lock the goal row (SELECT ... FOR UPDATE), so concurrent contributions
//     to one goal serialise and exactly one of them can unlock it.
//  2. If the goal is not active (unlocked or cancelled), return its state with
//     Counted false and write nothing. The contribution is deliberately NOT
//     recorded: it never counted toward anything, and a goal's contribution
//     rows always sum to its current.
//  3. INSERT the contribution ON CONFLICT (source_event_id) DO NOTHING. No row
//     back means the event was already counted (a replay): Counted false,
//     nothing changes.
//  4. Add the Bits to current; when current reaches target, set status
//     'unlocked' and unlocked_at in the same UPDATE. Overshoot is kept in
//     current. JustUnlocked is true only for this one call, because every
//     later call stops at step 2.
//
// Progress never goes down: current is only ever increased, by a positive
// amount, and only while the goal is active.
func (t *dbTx) AddContribution(c Contribution) (AddResult, error) {
	if err := validateContribution(c); err != nil {
		return AddResult{}, err
	}

	lockQ := `SELECT ` + goalColumns + `
		  FROM nivek.bits_goal
		 WHERE id = $1
		   FOR UPDATE`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, lockQ, c.GoalID)
	if err != nil {
		return AddResult{}, fmt.Errorf("lock bits goal %d: %w", c.GoalID, err)
	}
	goal, err := scanGoal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AddResult{}, fmt.Errorf("lock bits goal %d: %w", c.GoalID, ErrGoalNotFound)
		}
		return AddResult{}, fmt.Errorf("lock bits goal %d: %w", c.GoalID, err)
	}
	if goal.Status != StatusActive {
		return AddResult{Goal: goal}, nil
	}

	const insQ = `
		INSERT INTO nivek.bits_goal_contribution
		       (goal_id, source_event_id, chatter_twitch_id, chatter_login, bits, source)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (source_event_id) DO NOTHING
		RETURNING id`
	row, err = t.sess.SQL().QueryRowContext(t.ctx, insQ,
		c.GoalID, c.SourceEventID, c.ChatterTwitchID, c.ChatterLogin, c.Bits, c.Source)
	if err != nil {
		return AddResult{}, fmt.Errorf("insert bits goal contribution %d/%s: %w", c.GoalID, c.SourceEventID, err)
	}
	var contributionID int64
	if err := row.Scan(&contributionID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AddResult{Goal: goal}, nil
		}
		return AddResult{}, fmt.Errorf("insert bits goal contribution %d/%s: %w", c.GoalID, c.SourceEventID, err)
	}

	updQ := `
		UPDATE nivek.bits_goal
		   SET current     = current + $2,
		       status      = CASE WHEN current + $2 >= target THEN 'unlocked' ELSE status END,
		       unlocked_at = CASE WHEN current + $2 >= target THEN now() ELSE unlocked_at END
		 WHERE id = $1 AND status = 'active'
		RETURNING ` + goalColumns
	row, err = t.sess.SQL().QueryRowContext(t.ctx, updQ, c.GoalID, c.Bits)
	if err != nil {
		return AddResult{}, fmt.Errorf("add bits to goal %d: %w", c.GoalID, err)
	}
	updated, err := scanGoal(row)
	if err != nil {
		// sql.ErrNoRows cannot happen while we hold the row lock on an active
		// goal; any error here rolls the contribution insert back with it.
		return AddResult{}, fmt.Errorf("add bits to goal %d: %w", c.GoalID, err)
	}
	return AddResult{
		Goal:         updated,
		Counted:      true,
		JustUnlocked: updated.Status == StatusUnlocked,
	}, nil
}
