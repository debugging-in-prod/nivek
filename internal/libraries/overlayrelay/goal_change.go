package overlayrelay

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/upper/db/v4"
)

// GoalChange is a goal write made by a !goal command (create or cancel). It
// runs on goals, a bitsgoals.Store bound to ChangeGoal's transaction, and
// returns the goal as it is after the write.
type GoalChange func(ctx context.Context, goals bitsgoals.Store) (bitsgoals.Goal, error)

// GoalChangeResult is the outcome of ChangeGoal.
type GoalChangeResult struct {
	// Goal is what the change returned.
	Goal bitsgoals.Goal
	// Event is the KindGoal event appended for the change. It is set only
	// when Appended is true, and then it is committed: push it.
	Event    Event
	Appended bool
	// EmitErr is why no event was appended although emit was true (the
	// broadcaster could not be resolved, or the append failed or panicked).
	// The goal change itself still committed.
	EmitErr error
}

// GoalChangeMessageID is the log id of the goal event for a create or cancel:
// "goal:<goal id>:<status>" (status "active" after create, "cancelled" after
// cancel). B2's progress ids end in a number ("goal:<id>:<current>"), so the
// two never collide, and a goal is created once and cancelled at most once,
// so each id is written at most once.
func GoalChangeMessageID(g bitsgoals.Goal) string {
	return GoalMessageIDPrefix + strconv.FormatInt(g.ID, 10) + ":" + g.Status
}

// goalChangeEffect appends the KindGoal event for a successful change. A var
// so tests can make the append fail inside the real transaction.
var goalChangeEffect = func(g bitsgoals.Goal) Effect {
	return func(tx EffectTx, _ Event) error {
		payload, err := json.Marshal(NewGoalPayload(g))
		if err != nil {
			return fmt.Errorf("encode goal payload: %w", err)
		}
		if _, _, err := tx.Append(GoalChangeMessageID(g), KindGoal, payload); err != nil {
			return fmt.Errorf("append goal event: %w", err)
		}
		return nil
	}
}

// ChangeGoal runs change in one transaction and, when it succeeds and emit is
// true, appends a KindGoal event with the goal's full state to the channel's
// relay log in the same transaction. Nothing is pushed here: the caller pushes
// GoalChangeResult.Event after this returns, i.e. after commit.
//
// emit is the "broadcaster has an active overlay device" gate, as for
// GoalEffect. The append is the side effect and the goal change is the main
// write, so the isolation runs the other way round from IngestWith:
//
//   - A change error (e.g. bitsgoals.ErrActiveGoalExists,
//     bitsgoals.ErrNoActiveGoal) rolls everything back and is returned
//     unchanged; nothing is appended.
//   - The append runs inside a SAVEPOINT with panic recovery (runEffect). If
//     it fails, it is rolled back to the savepoint, the change still commits,
//     and the failure is reported in EmitErr for the caller to log. A failure
//     to resolve the broadcaster is reported the same way.
//   - If the savepoint statements themselves fail (the connection is gone),
//     the change cannot commit either and ChangeGoal returns an error, as the
//     change alone would have.
//
// The caller should hold the broadcaster's ingest lock across ChangeGoal and
// the push, like every other producer, so live frames go out in seq order.
func (s *service) ChangeGoal(ctx context.Context, channelTwitchID string, emit bool, change GoalChange) (GoalChangeResult, error) {
	var (
		userID  int
		emitErr error
	)
	if emit {
		id, err := s.resolveBroadcaster(channelTwitchID)
		if err != nil {
			emit, emitErr = false, err
		}
		userID = id
	}

	var res GoalChangeResult
	err := s.session().TxContext(ctx, func(tx db.Session) error {
		// The driver may re-run this function; start clean each time.
		res = GoalChangeResult{EmitErr: emitErr}
		goal, err := change(ctx, bitsgoals.NewStore(tx))
		if err != nil {
			return err
		}
		res.Goal = goal
		if !emit {
			return nil
		}
		appended, effectErr, fatal := appendWithRetry(ctx, tx, userID, goalChangeEffect(goal))
		if fatal != nil {
			return fatal
		}
		if effectErr != nil {
			res.EmitErr = effectErr
			return nil
		}
		if len(appended) > 0 {
			res.Event, res.Appended = appended[0], true
		}
		return nil
	}, nil)
	if err != nil {
		return GoalChangeResult{}, err
	}
	return res, nil
}

// appendWithRetry runs effect under runEffect's savepoint, retrying it when
// it lost the race for a cursor position: after ROLLBACK TO SAVEPOINT the
// transaction is usable again and the next statement reads a fresh MAX(seq).
// Callers hold the ingest lock, so this is defensive.
func appendWithRetry(ctx context.Context, tx db.Session, userID int, effect Effect) (appended []Event, effectErr, fatal error) {
	for attempt := 0; attempt < seqRetries; attempt++ {
		appended, effectErr, fatal = runEffect(ctx, tx, userID, Event{}, effect)
		if fatal != nil || effectErr == nil || !isSeqConflict(effectErr) {
			return appended, effectErr, fatal
		}
	}
	return nil, fmt.Errorf("append goal event: exhausted %d attempts competing for a cursor position: %w", seqRetries, effectErr), nil
}
