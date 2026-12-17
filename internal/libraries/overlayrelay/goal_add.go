package overlayrelay

import (
	"context"
	"fmt"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/upper/db/v4"
)

// GoalAddResult is the outcome of AddToGoal.
type GoalAddResult struct {
	// Result is bitsgoals.AddManual's outcome: the goal after the add,
	// Counted, and JustUnlocked for the one add that unlocked it.
	Result bitsgoals.AddResult
	// Events are the goal (and, on unlock, goal_unlocked) events appended for
	// the add, in seq order. They are committed: push them in order.
	Events []Event
	// EmitErr is why nothing was appended although emit was true (the
	// broadcaster could not be resolved). The add itself still committed.
	EmitErr error
}

// AddToGoal counts a broadcaster's manual add (bitsgoals.AddManual) toward
// the channel's active goal in one transaction.
//
// It is the same path real Bits take through GoalEffect, minus the Bits event
// itself (a test add must not show a cheer alert): the contribution goes
// through bitsgoals.Tx.AddContribution (goal row lock, replay-once,
// unlock-once), and when it counts and emit is true the events are appended by
// the same appendGoalProgress in the same transaction: a KindGoal event with
// the goal's full state and, for the add that reaches the target, exactly one
// KindGoalUnlocked event. goal_unlocked's top contributor never names the
// manual add (bitsgoals.TopContributors leaves ManualChatterID out).
//
// The add and its events are atomic, like GoalEffect's count and events: if
// an append fails, the whole add rolls back and the error is returned, so a
// committed unlock always has its goal_unlocked event (when emit is true).
// The top-contributor lookup is display-only: its failure goes to warn and
// the field is omitted. A panic is recovered into an error (callEffect).
//
// No active goal is bitsgoals.ErrNoActiveGoal (nothing written). emit is the
// "broadcaster has an active overlay device" gate; a broadcaster that cannot
// be resolved still gets the add, reported in EmitErr. Nothing is pushed
// here: the caller pushes Events after this returns, i.e. after commit, and
// should hold the broadcaster's ingest lock across both, like every other
// producer.
func (s *service) AddToGoal(ctx context.Context, req bitsgoals.AddRequest, emit bool, warn func(error)) (GoalAddResult, error) {
	var (
		userID  int
		emitErr error
	)
	if emit {
		id, err := s.resolveBroadcaster(req.ChannelTwitchID)
		if err != nil {
			emit, emitErr = false, err
		}
		userID = id
	}

	for attempt := 0; attempt < seqRetries; attempt++ {
		var res GoalAddResult
		err := s.session().TxContext(ctx, func(tx db.Session) error {
			// The driver may re-run this function; start clean each time.
			res = GoalAddResult{EmitErr: emitErr}
			etx := &effectTx{ctx: ctx, sess: tx, userID: userID}
			if err := callEffect(manualAddEffect(req, emit, warn, &res.Result), etx, Event{}); err != nil {
				return err
			}
			res.Events = etx.followUps
			return nil
		}, nil)
		if err == nil {
			return res, nil
		}
		if !isSeqConflict(err) {
			return GoalAddResult{}, err
		}
		// Lost the race for a cursor position: the whole add rolled back.
		// Callers hold the ingest lock, so this is defensive.
	}
	return GoalAddResult{}, fmt.Errorf("manual goal add: exhausted %d attempts competing for a cursor position", seqRetries)
}

// manualAddEffect counts req inside the transaction and, when it counted and
// emit is true, appends its goal events. out receives the add's result.
func manualAddEffect(req bitsgoals.AddRequest, emit bool, warn func(error), out *bitsgoals.AddResult) Effect {
	return func(tx EffectTx, _ Event) error {
		gtx := newGoalTx(tx.Context(), tx.Session())
		res, err := bitsgoals.AddManual(gtx, req)
		if err != nil {
			return err
		}
		*out = res
		if !res.Counted || !emit {
			return nil
		}
		return appendGoalProgress(tx, gtx, res, warn)
	}
}
