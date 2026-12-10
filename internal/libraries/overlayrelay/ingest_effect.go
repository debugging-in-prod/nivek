package overlayrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/upper/db/v4"
)

// effectSavepoint names the savepoint IngestWith wraps an effect in.
const effectSavepoint = "overlay_ingest_effect"

// Effect is extra work done in the same transaction as a newly appended event
// (today: counting Bits toward a goal, GoalEffect). It runs only when the
// event is new, never for a replay. It may run more than once if the whole
// transaction is retried (a lost cursor race), so it must not keep state
// outside tx between calls.
type Effect func(tx EffectTx, event Event) error

// EffectTx is what an Effect can use inside the ingest transaction.
type EffectTx interface {
	Context() context.Context
	// Session is the transaction's session. Statements on it commit or roll
	// back with the event.
	Session() db.Session
	// Append adds a follow-up event to the same broadcaster's log, in this
	// transaction, right after the triggering event. inserted is false when an
	// event with messageID already exists (nothing is appended).
	Append(messageID string, kind Kind, payload json.RawMessage) (event Event, inserted bool, err error)
}

// IngestResult is the outcome of IngestWith.
type IngestResult struct {
	// Event and IsNew are what Ingest returns.
	Event Event
	IsNew bool
	// FollowUps are the events the effect appended, in seq order. They are
	// only set when the effect succeeded and the transaction committed; push
	// them after Event.
	FollowUps []Event
	// EffectErr is the effect's failure (an error or a recovered panic). The
	// effect's writes were rolled back; the event itself was still committed.
	EffectErr error
}

type effectTx struct {
	ctx       context.Context
	sess      db.Session
	userID    int
	followUps []Event
}

func (t *effectTx) Context() context.Context { return t.ctx }
func (t *effectTx) Session() db.Session      { return t.sess }

func (t *effectTx) Append(messageID string, kind Kind, payload json.RawMessage) (Event, bool, error) {
	ev, inserted, err := appendEvent(t.sess, t.userID, Incoming{
		TwitchMessageID: messageID,
		Kind:            kind,
		Payload:         payload,
	})
	if err != nil {
		return Event{}, false, err
	}
	if inserted {
		t.followUps = append(t.followUps, ev)
	}
	return ev, inserted, nil
}

// IngestWith appends the event like Ingest, and when it is new, runs effect in
// the same transaction.
//
// Error isolation (the design rule): the effect is exactly-once with the event,
// but it can never stop the event from being stored.
//
//   - Exactly-once. The effect's writes share the event's transaction, so they
//     commit together or not at all: a Twitch redelivery is a dedupe replay
//     (IsNew false) and runs no effect, and a crash before commit loses both,
//     after which Twitch retries the whole thing.
//   - Isolation. In Postgres one failed statement aborts the whole
//     transaction, so the effect runs inside SAVEPOINT. If it returns an
//     error or panics (the panic is recovered), the transaction is rolled back
//     to the savepoint: the effect's writes are undone, the event's insert is
//     kept, the transaction commits as before, and the failure is reported in
//     IngestResult.EffectErr for the caller to log. A goal bug therefore costs
//     that one goal contribution, never the cheer, power-up or extension
//     purchase.
//   - If the savepoint statements themselves fail (the connection is gone),
//     the transaction cannot commit either, and IngestWith returns an error,
//     exactly as a failed Ingest does, so Twitch retries.
//
// Nothing is pushed here: the caller pushes Event and FollowUps after this
// returns, i.e. after commit, so a rolled-back event never reaches an overlay.
func (s *service) IngestWith(in Incoming, effect Effect) (IngestResult, error) {
	userID, err := s.resolveBroadcaster(in.BroadcasterUserID)
	if err != nil {
		return IngestResult{}, err
	}

	// Not tied to any request: like Ingest, a started ingest is finished even
	// if the caller has gone away.
	ctx := context.Background()
	for attempt := 0; attempt < seqRetries; attempt++ {
		var res IngestResult
		err := s.session().TxContext(ctx, func(tx db.Session) error {
			res = IngestResult{}
			event, inserted, err := appendEvent(tx, userID, in)
			if err != nil {
				return err
			}
			res.Event, res.IsNew = event, inserted
			if !inserted || effect == nil {
				return nil
			}
			followUps, effectErr, fatal := runEffect(ctx, tx, userID, event, effect)
			if fatal != nil {
				return fatal
			}
			res.FollowUps, res.EffectErr = followUps, effectErr
			return nil
		}, nil)
		if err == nil {
			return res, nil
		}
		if !isSeqConflict(err) {
			return IngestResult{}, err
		}
		// Lost the race for the event's cursor position: the whole transaction
		// (event and effect) rolled back. Retry it.
	}
	return IngestResult{}, fmt.Errorf("append event: exhausted %d attempts competing for a cursor position", seqRetries)
}

// runEffect runs effect between SAVEPOINT and RELEASE / ROLLBACK TO SAVEPOINT.
// effectErr is a contained failure (rolled back, transaction still usable);
// fatal means the transaction itself is unusable and must not commit.
func runEffect(ctx context.Context, tx db.Session, userID int, event Event, effect Effect) (followUps []Event, effectErr, fatal error) {
	if _, err := tx.SQL().ExecContext(ctx, "SAVEPOINT "+effectSavepoint); err != nil {
		return nil, nil, fmt.Errorf("savepoint before ingest effect: %w", err)
	}
	etx := &effectTx{ctx: ctx, sess: tx, userID: userID}
	if err := callEffect(effect, etx, event); err != nil {
		if _, rbErr := tx.SQL().ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+effectSavepoint); rbErr != nil {
			return nil, nil, errors.Join(err, fmt.Errorf("rollback ingest effect: %w", rbErr))
		}
		if _, relErr := tx.SQL().ExecContext(ctx, "RELEASE SAVEPOINT "+effectSavepoint); relErr != nil {
			return nil, nil, errors.Join(err, fmt.Errorf("release ingest effect savepoint: %w", relErr))
		}
		return nil, err, nil
	}
	if _, err := tx.SQL().ExecContext(ctx, "RELEASE SAVEPOINT "+effectSavepoint); err != nil {
		return nil, nil, fmt.Errorf("release ingest effect savepoint: %w", err)
	}
	return etx.followUps, nil, nil
}

// callEffect turns a panic in effect into an error, so it is contained like
// one.
func callEffect(effect Effect, tx EffectTx, event Event) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("ingest effect panicked: %v", r)
		}
	}()
	return effect(tx, event)
}
