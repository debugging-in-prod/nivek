package overlayrelay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
	"github.com/upper/db/v4"
)

// pgUniqueViolation is the Postgres SQLSTATE for a unique-constraint violation.
const pgUniqueViolation = "23505"

// ErrUnknownBroadcaster means a verified notification arrived for a Twitch
// channel with no local user row. Subscriptions outlive the account that
// created them, so this is expected during cleanup, not a fault.
var ErrUnknownBroadcaster = errors.New("no local user for broadcaster")

// ErrDeviceNotFound covers both "no such token" and "token was revoked". The
// two are deliberately indistinguishable to a caller holding a bad token.
var ErrDeviceNotFound = errors.New("device token not recognised")

// seqRetries bounds the retry loop when two notifications for the same
// broadcaster race for the next cursor position.
const seqRetries = 5

// MaxReplay is the page size for backlog replay: the connect handler pages
// through a reconnect's backlog MaxReplay events at a time rather than building
// one unbounded response, and bounds the total replayed per connection itself.
const MaxReplay = 500

type Service interface {
	Ingest(in Incoming) (Event, bool, error)
	// IngestWith is Ingest plus effect, run in the same transaction only when
	// the event is new. A failing or panicking effect is rolled back to a
	// savepoint and reported in IngestResult.EffectErr; the event itself still
	// commits. See IngestWith on service for the full contract.
	IngestWith(in Incoming, effect Effect) (IngestResult, error)
	EventsAfter(userID int, since int64, limit int) ([]Event, error)

	// CurrentGoal returns the Bits goal a user's overlay should draw on
	// connect: the active goal, else one unlocked within
	// GoalStateUnlockedWindow of now. found is false when there is neither.
	CurrentGoal(userID int, now time.Time) (goal bitsgoals.Goal, found bool, err error)
	// ChangeGoal runs a !goal create or cancel in one transaction and, when it
	// succeeds and emit is true, appends a KindGoal event with the goal's full
	// state in the same transaction. An append failure never fails the change.
	// See ChangeGoal on service for the full contract.
	ChangeGoal(ctx context.Context, channelTwitchID string, emit bool, change GoalChange) (GoalChangeResult, error)
	// AddToGoal counts the broadcaster's manual "!goal add" toward the active
	// goal through the same contribution path as real Bits and, when emit is
	// true, appends the same goal / goal_unlocked events in the same
	// transaction. See AddToGoal on service for the full contract.
	AddToGoal(ctx context.Context, req bitsgoals.AddRequest, emit bool, warn func(error)) (GoalAddResult, error)

	CreateDevice(userID int, label string) (string, Device, error)
	AuthenticateDevice(token string) (*Device, error)
	ListDevices(userID int) ([]Device, error)
	RevokeDevice(userID int, deviceID int) error

	// HasActiveDevice reports whether one broadcaster has a non-revoked overlay
	// device. This is the capability gate behind nivek.command.requires:
	// provisioning, not liveness. A streamer whose overlay is merely closed
	// still owns their overlay commands -- the socket coming and going is not a
	// reason to hand their triggers back.
	HasActiveDevice(broadcasterTwitchID string) (bool, error)

	// BroadcastersWithActiveDevices returns the distinct Twitch ids of users who
	// hold at least one non-revoked overlay device. It is the set the overlay
	// EventSub subscriptions are reconciled against: a broadcaster wants cheer /
	// power-up events exactly when they run the overlay, i.e. have a device.
	// (Redemptions are also kept for broadcasters who buy coins with channel
	// points; core-api adds those from the slots settings.)
	BroadcastersWithActiveDevices() ([]string, error)

	// BroadcasterIdentity returns the Twitch id and lowercase login of a
	// local user, each "" when the user has none. The connect endpoint sends
	// them in the ready frame and uses the id to look up the overlay
	// subscription types confirmed for the broadcaster (EnabledSubscriptions).
	BroadcasterIdentity(userID int) (BroadcasterIdentity, error)
}

type service struct {
	nivek nivek.NivekService
	users user.NivekUserService
}

func NewService(svc nivek.NivekService) Service {
	return &service{nivek: svc, users: user.NewService(svc)}
}

func (s *service) session() db.Session {
	return s.nivek.Postgres().GetDefaultConnection()
}

// Ingest resolves the broadcaster to a local user and appends the event.
//
// The bool reports whether this was new. Twitch retries deliveries whenever an
// acknowledgement is slow or lost, so the same notification arriving twice is
// routine -- and for a paid interaction, acting on it twice is the one failure
// that cannot be undone. Deduplication therefore lives here, at the durable
// boundary, rather than anywhere downstream.
func (s *service) Ingest(in Incoming) (Event, bool, error) {
	userID, err := s.resolveBroadcaster(in.BroadcasterUserID)
	if err != nil {
		return Event{}, false, err
	}

	for attempt := 0; attempt < seqRetries; attempt++ {
		event, inserted, err := appendEvent(s.session(), userID, in)
		if err == nil {
			return event, inserted, nil
		}
		if !isSeqConflict(err) {
			return Event{}, false, err
		}
		// Another notification for this broadcaster took the cursor position
		// between our MAX(seq) read and the insert. Recompute and retry.
	}

	return Event{}, false, fmt.Errorf("append event: exhausted %d attempts competing for a cursor position", seqRetries)
}

// resolveBroadcaster maps a Twitch broadcaster id to the local user id.
func (s *service) resolveBroadcaster(broadcasterTwitchID string) (int, error) {
	broadcaster, err := s.users.GetUserByBroadcasterId(broadcasterTwitchID)
	if err != nil {
		// A genuine no-such-row is the expected "subscription outlived the
		// account" case: report it as ErrUnknownBroadcaster so the handler acks
		// (204) and Twitch stops retrying. Any OTHER error is a transient DB
		// failure -- surface it unchanged so the handler returns 5xx and Twitch
		// retries, rather than acking and losing a paid event forever.
		if errors.Is(err, db.ErrNoMoreRows) {
			return 0, fmt.Errorf("%w: %s", ErrUnknownBroadcaster, broadcasterTwitchID)
		}
		return 0, fmt.Errorf("resolve broadcaster %s: %w", broadcasterTwitchID, err)
	}
	if broadcaster == nil {
		// Defensive: .One() never returns (nil, nil), but a nil user with no
		// error still means we have nowhere to attribute the event.
		return 0, fmt.Errorf("%w: %s", ErrUnknownBroadcaster, broadcasterTwitchID)
	}
	return broadcaster.Id, nil
}

// appendEvent assigns the next per-user cursor position and inserts, on sess
// (the default session, or a transaction's).
//
// The seq subquery and the insert are one statement so they share a snapshot;
// the UNIQUE (user_id, seq) constraint converts a lost race into an error the
// caller retries, instead of two events quietly sharing a position and one of
// them becoming unreachable to a cursor reader. Inside a transaction the
// subquery also sees the transaction's own earlier inserts, so several appends
// in one transaction get consecutive seqs.
func appendEvent(sess db.Session, userID int, in Incoming) (Event, bool, error) {
	const query = `
		INSERT INTO nivek.overlay_event (user_id, seq, twitch_message_id, kind, payload)
		SELECT $1, COALESCE(MAX(seq), 0) + 1, $2, $3, $4::jsonb
		  FROM nivek.overlay_event WHERE user_id = $1
		ON CONFLICT ON CONSTRAINT overlay_event_message_uniq DO NOTHING
		RETURNING seq, created_at`

	row, err := sess.SQL().QueryRow(query, userID, in.TwitchMessageID, string(in.Kind), string(in.Payload))
	if err != nil {
		return Event{}, false, fmt.Errorf("append event: %w", err)
	}

	var (
		seq       int64
		createdAt time.Time
	)
	if err := row.Scan(&seq, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// ON CONFLICT DO NOTHING fired: we already have this message.
			return Event{}, false, nil
		}
		return Event{}, false, fmt.Errorf("append event: %w", err)
	}

	return Event{
		UserId:          userID,
		Seq:             seq,
		TwitchMessageId: in.TwitchMessageID,
		Kind:            in.Kind,
		Payload:         in.Payload,
		CreatedAt:       createdAt,
	}, true, nil
}

// isSeqConflict distinguishes losing the race for a cursor position (retryable)
// from any other database failure (not).
//
// A unique violation here can only be the seq index: the message-id conflict is
// absorbed by ON CONFLICT DO NOTHING and never surfaces as an error. Matching
// the SQLSTATE is robust to the constraint being renamed or the driver
// reformatting its message; the constraint-name substring is a fallback for the
// case where the driver error is wrapped past errors.As's reach.
func isSeqConflict(err error) bool {
	if err == nil {
		return false
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == pgUniqueViolation
	}
	return strings.Contains(err.Error(), "overlay_event_seq_uniq")
}

// BroadcastersWithActiveDevices returns the distinct twitch ids of users with a
// non-revoked overlay device. Rows with a null/empty twitch_id are excluded --
// they can't be a subscription's broadcaster_user_id.
func (s *service) HasActiveDevice(broadcasterTwitchID string) (bool, error) {
	if strings.TrimSpace(broadcasterTwitchID) == "" {
		return false, nil
	}

	const query = `
		SELECT EXISTS (
			SELECT 1
			  FROM nivek.overlay_device d
			  JOIN nivek.users u ON u.id = d.user_id
			 WHERE u.twitch_id = $1
			   AND d.revoked_at IS NULL
		)`

	row, err := s.session().SQL().QueryRow(query, broadcasterTwitchID)
	if err != nil {
		return false, fmt.Errorf("has active device %s: %w", broadcasterTwitchID, err)
	}

	var has bool
	if err := row.Scan(&has); err != nil {
		return false, fmt.Errorf("has active device %s: %w", broadcasterTwitchID, err)
	}
	return has, nil
}

func (s *service) BroadcastersWithActiveDevices() ([]string, error) {
	const query = `
		SELECT DISTINCT u.twitch_id
		  FROM nivek.overlay_device d
		  JOIN nivek.users u ON u.id = d.user_id
		 WHERE d.revoked_at IS NULL
		   AND u.twitch_id IS NOT NULL
		   AND u.twitch_id <> ''`

	rows, err := s.session().SQL().Query(query)
	if err != nil {
		return nil, fmt.Errorf("broadcasters with active devices: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan twitch_id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("broadcasters with active devices: %w", err)
	}
	return ids, nil
}

func (s *service) BroadcasterIdentity(userID int) (BroadcasterIdentity, error) {
	u, err := s.users.GetUserById(userID)
	if err != nil {
		return BroadcasterIdentity{}, fmt.Errorf("broadcaster identity for user %d: %w", userID, err)
	}
	return broadcasterIdentityOf(u.TwitchID, u.TwitchLogin), nil
}

// broadcasterIdentityOf normalises a user row's Twitch id and login: trimmed,
// the login lowercased (Twitch logins are lowercase; this is the channel
// name), and "" for a NULL column.
func broadcasterIdentityOf(twitchID, twitchLogin *string) BroadcasterIdentity {
	var b BroadcasterIdentity
	if twitchID != nil {
		b.UserID = strings.TrimSpace(*twitchID)
	}
	if twitchLogin != nil {
		b.UserLogin = strings.ToLower(strings.TrimSpace(*twitchLogin))
	}
	return b
}

// EventsAfter returns the backlog an overlay missed, oldest first.
//
// Legacy 'command' rows are deliberately excluded. The relay used to route chat
// commands to the overlay as kind='command' (removed in fe9d93a), and those rows
// may still sit in nivek.overlay_event. A cheer that landed during a restart
// must still be honoured, which is the whole reason the log exists -- but a
// chat command was a request to do something NOW. Replaying "!nuke" twenty
// minutes later drops a nuke on stream with nobody around who asked for it.
// Nothing writes kind='command' any more, so this filter only guards old rows;
// it stays a literal rather than a Kind constant so no new code is tempted to
// start emitting it again.
func (s *service) EventsAfter(userID int, since int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > MaxReplay {
		limit = MaxReplay
	}

	const query = `
		SELECT seq, twitch_message_id, kind, payload, created_at
		  FROM nivek.overlay_event
		 WHERE user_id = $1 AND seq > $2 AND kind <> 'command'
		 ORDER BY seq ASC
		 LIMIT $3`

	rows, err := s.session().SQL().Query(query, userID, since, limit)
	if err != nil {
		return nil, fmt.Errorf("read events after %d: %w", since, err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var (
			event   Event
			payload []byte
		)
		if err := rows.Scan(&event.Seq, &event.TwitchMessageId, &event.Kind, &payload, &event.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		event.UserId = userID
		event.Payload = json.RawMessage(payload)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events after %d: %w", since, err)
	}
	return events, nil
}

// CreateDevice mints a token for userID. The plaintext is returned exactly
// once; only its hash is persisted.
//
// One active token per user: minting replaces. A streamer runs a single live
// overlay, and multiple tokens serve no purpose the displace-on-connect registry
// does not already cover, so a new token revokes any existing active ones. Doing
// both in a transaction means a user never ends up with two live tokens or none.
func (s *service) CreateDevice(userID int, label string) (string, Device, error) {
	token, hash, err := MintToken()
	if err != nil {
		return "", Device{}, err
	}

	now := time.Now().UTC()
	device := Device{
		UserId:    userID,
		TokenHash: hash,
		Label:     strings.TrimSpace(label),
		CreatedAt: now,
	}

	err = s.session().Tx(func(tx db.Session) error {
		if err := tx.Collection(TableDevice).
			Find(db.Cond{"user_id": userID, "revoked_at": nil}).
			Update(map[string]any{"revoked_at": now}); err != nil {
			return fmt.Errorf("revoke prior overlay devices: %w", err)
		}
		// Floor this device's replay at the current tail. A newly paired overlay
		// connects with since=0; without this the connect handler would replay the
		// user's entire durable log (every past redemption re-fires on stream).
		// Reading MAX(seq) inside the same tx keeps it consistent with the events
		// already committed; anything appended after this point is genuinely new
		// and should reach the overlay.
		var startSeq int64
		row, err := tx.SQL().QueryRow(
			`SELECT COALESCE(MAX(seq), 0) FROM nivek.overlay_event WHERE user_id = $1`, userID)
		if err != nil {
			return fmt.Errorf("read overlay event tail: %w", err)
		}
		if err := row.Scan(&startSeq); err != nil {
			return fmt.Errorf("scan overlay event tail: %w", err)
		}
		device.StartSeq = startSeq

		result, err := tx.Collection(TableDevice).Insert(device)
		if err != nil {
			return fmt.Errorf("create overlay device: %w", err)
		}
		// Populate the generated primary key so the mint response carries the real
		// device id (callers revoke/display by it); a bare Insert leaves it zero.
		if id, ok := result.ID().(int64); ok {
			device.Id = int(id)
		}
		return nil
	})
	if err != nil {
		return "", Device{}, err
	}
	return token, device, nil
}

// AuthenticateDevice resolves a presented token and records the sighting.
func (s *service) AuthenticateDevice(token string) (*Device, error) {
	if !LooksLikeToken(token) {
		return nil, ErrDeviceNotFound
	}

	var device Device
	err := deviceTable(s.nivek).
		Find(db.Cond{"token_hash": HashToken(token), "revoked_at": nil}).
		One(&device)
	if err != nil {
		if errors.Is(err, db.ErrNoMoreRows) {
			return nil, ErrDeviceNotFound
		}
		return nil, fmt.Errorf("authenticate overlay device: %w", err)
	}

	// Record the sighting off the handshake path: it is best-effort (a failure
	// must not deny a valid connection) and this runs on every reconnect, so the
	// write should not add a round-trip to connection setup. Set the field
	// optimistically on the returned device and fire the update async.
	now := time.Now().UTC()
	device.LastSeenAt = &now
	go func(id int) {
		if err := deviceTable(s.nivek).Find(db.Cond{"id": id}).Update(map[string]any{"last_seen_at": now}); err != nil {
			s.nivek.Logger().Warnf("overlay device %d: could not record last_seen_at: %s", id, err.Error())
		}
	}(device.Id)

	return &device, nil
}

func (s *service) ListDevices(userID int) ([]Device, error) {
	var devices []Device
	err := deviceTable(s.nivek).
		Find(db.Cond{"user_id": userID, "revoked_at": nil}).
		OrderBy("created_at").
		All(&devices)
	if err != nil {
		return nil, fmt.Errorf("list overlay devices: %w", err)
	}
	return devices, nil
}

// RevokeDevice is scoped by user so one streamer cannot revoke another's token
// by guessing an id.
func (s *service) RevokeDevice(userID int, deviceID int) error {
	// Update over a Result runs an Exec: a WHERE matching zero rows returns nil,
	// not ErrNoMoreRows, so a bad/other-user's/already-revoked id would silently
	// look like success. Check the row exists first and surface ErrDeviceNotFound
	// (which the handler maps to 404) when it does not.
	cond := db.Cond{"id": deviceID, "user_id": userID, "revoked_at": nil}

	var device Device
	if err := deviceTable(s.nivek).Find(cond).One(&device); err != nil {
		if errors.Is(err, db.ErrNoMoreRows) {
			return ErrDeviceNotFound
		}
		return fmt.Errorf("revoke overlay device %d: %w", deviceID, err)
	}

	if err := deviceTable(s.nivek).Find(cond).Update(map[string]any{"revoked_at": time.Now().UTC()}); err != nil {
		return fmt.Errorf("revoke overlay device %d: %w", deviceID, err)
	}
	return nil
}
