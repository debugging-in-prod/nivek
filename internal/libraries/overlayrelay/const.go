// Package overlayrelay delivers Twitch monetisation events (cheers, channel
// point redemptions) to a streamer's overlay application running on their own
// machine.
//
// The overlay cannot be reached from here: it sits behind residential NAT. So
// it dials out over wss:// and holds the connection, and we push down it. That
// also means the socket is unreliable by nature -- the overlay is closed
// between streams, restarts, loses wifi -- so every event is written to a
// durable per-broadcaster log first and pushed second. The overlay tracks a
// cursor and replays anything it missed on reconnect.
package overlayrelay

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/upper/db/v4"
)

const (
	TableDevice = "overlay_device"
	TableEvent  = "overlay_event"
)

func deviceTable(svc nivek.NivekService) db.Collection {
	return svc.Postgres().GetDefaultConnection().Collection(TableDevice)
}

// Kind discriminates the event payloads an overlay can act on.
type Kind string

const (
	KindCheer      Kind = "cheer"
	KindRedemption Kind = "redemption"
	KindPowerUp    Kind = "power_up"
	KindExtension  Kind = "extension"
	// KindFollow, KindSubscribe, KindSubGift, KindResub and KindRaid are the
	// channel.follow, channel.subscribe, channel.subscription.gift,
	// channel.subscription.message and (incoming) channel.raid notifications.
	// None counts toward a Bits goal.
	KindFollow    Kind = "follow"
	KindSubscribe Kind = "subscribe"
	KindSubGift   Kind = "sub_gift"
	KindResub     Kind = "resub"
	KindRaid      Kind = "raid"
	// KindSlots is a !slots spin result. Produced by core-api's bot spin
	// endpoint (POST /bot/slots/spin), not by Twitch EventSub.
	KindSlots Kind = "slots"
	// KindRoulette is a !roulette spin result. Produced by core-api's bot
	// roulette endpoint (POST /bot/roulette/spin), not by Twitch EventSub.
	KindRoulette Kind = "roulette"
	// KindGoal carries a group Bits goal's full state (GoalPayload). Produced
	// in the same transaction as the Bits event (cheer, power_up, extension)
	// that counted toward the goal, in the same transaction as a !goal create
	// or cancel (ChangeGoal), and also sent once after "ready" without a seq
	// (GoalStateFrame).
	KindGoal Kind = "goal"
	// KindGoalUnlocked carries a GoalUnlockedPayload (the GoalPayload fields
	// plus the optional top contributor) and is produced exactly once per goal,
	// right after the KindGoal event of the contribution that unlocked it.
	KindGoalUnlocked Kind = "goal_unlocked"
)

// GoalUnlockedPayload is the KindGoalUnlocked payload: the goal's full state
// (the GoalPayload fields, flattened) plus the goal's top contributor for the
// overlay's thank-you. TopContributor is omitted when the goal has no
// contributions or the lookup failed (see GoalEffect). Overlays that predate
// it ignore the unknown field. Only goal_unlocked carries it; KindGoal frames
// stay a plain GoalPayload.
type GoalUnlockedPayload struct {
	GoalPayload
	TopContributor *GoalContributor `json:"top_contributor,omitempty"`
}

// GoalContributor is a contributor as the overlay shows it. Name is
// bitsgoals.Contributor.DisplayName: "Anonymous" for the pooled anonymous
// Bits (with Anonymous true), otherwise the chatter's login, which may be ""
// (an extension purchase names no login); the overlay picks its own
// placeholder then. Bits is the contributor's total toward the goal.
type GoalContributor struct {
	Name      string `json:"name"`
	Bits      int64  `json:"bits"`
	Anonymous bool   `json:"anonymous"`
}

// GoalPayload is a group Bits goal's full state, for KindGoal (and embedded
// in GoalUnlockedPayload for KindGoalUnlocked). Every frame carries everything the overlay needs to draw
// the bar, so a client never has to apply deltas. For one goal id, current
// never decreases. This is a contract with the overlay client: keep the field
// names stable.
type GoalPayload struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Current   int64  `json:"current"`
	Target    int64  `json:"target"`
	Status    string `json:"status"`
	EffectKey string `json:"effect_key"`
}

const (
	// GoalMessageIDPrefix namespaces a goal progress event's id
	// ("goal:<goal id>:<current>"). current strictly increases with every
	// counted contribution, so the id is unique per progress step and fits
	// overlay_event.twitch_message_id (VARCHAR(64)) whatever the source id.
	// A !goal create or cancel uses "goal:<goal id>:<status>" under the same
	// prefix (GoalChangeMessageID); a status is never a number, so the two
	// forms never collide.
	GoalMessageIDPrefix = "goal:"
	// GoalUnlockedMessageIDPrefix namespaces the unlock event's id
	// ("goal_unlocked:<goal id>"). One id per goal, so the
	// (user_id, twitch_message_id) unique constraint also guarantees the unlock
	// is logged at most once.
	GoalUnlockedMessageIDPrefix = "goal_unlocked:"
	// GoalStateMessageIDPrefix namespaces the after-ready state frame's id
	// ("goal_state:<goal id>:<current>"). That frame is never stored.
	GoalStateMessageIDPrefix = "goal_state:"
)

// GoalStateUnlockedWindow is how long after an unlock the after-ready state
// frame still shows the unlocked goal (when there is no active one), so an
// overlay restarted just after an unlock can still draw the bar complete.
// Older unlocks are history and send nothing.
const GoalStateUnlockedWindow = 10 * time.Minute

// Device is one registered overlay client. Token holds sha256(token) hex; the
// plaintext exists only in the response to the mint call.
type Device struct {
	Id     int `db:"id,omitempty" json:"id"`
	UserId int `db:"user_id" json:"user_id"`
	// StartSeq is the per-user event seq this device begins at. Replay is floored
	// to it so a freshly minted device (which connects with since=0) never
	// re-executes events stored before it existed. Set to the user's MAX(seq) at
	// mint time; existing/legacy devices carry 0 and replay from their own cursor.
	StartSeq   int64      `db:"start_seq" json:"-"`
	TokenHash  string     `db:"token_hash" json:"-"`
	Label      string     `db:"label" json:"label"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	LastSeenAt *time.Time `db:"last_seen_at" json:"last_seen_at,omitempty"`
	RevokedAt  *time.Time `db:"revoked_at" json:"revoked_at,omitempty"`
}

// Event is one stored notification.
type Event struct {
	Id              int64           `db:"id,omitempty" json:"-"`
	UserId          int             `db:"user_id" json:"-"`
	Seq             int64           `db:"seq" json:"seq"`
	TwitchMessageId string          `db:"twitch_message_id" json:"id"`
	Kind            Kind            `db:"kind" json:"kind"`
	Payload         json.RawMessage `db:"payload" json:"data"`
	CreatedAt       time.Time       `db:"created_at" json:"ts"`
}

// Incoming is a verified EventSub notification on its way into the log, before
// it has been matched to a local user or assigned a cursor position.
type Incoming struct {
	// TwitchMessageID is the Twitch-Eventsub-Message-Id header. Twitch retries
	// deliveries, so this is the idempotency key -- not the payload contents.
	TwitchMessageID   string
	BroadcasterUserID string
	Kind              Kind
	Payload           json.RawMessage
}

// CheerPayload is the subset of channel.cheer an overlay needs. Anonymous
// cheers arrive with no user identity at all, so those fields stay empty.
type CheerPayload struct {
	UserID      string `json:"user_id,omitempty"`
	UserLogin   string `json:"user_login,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	IsAnonymous bool   `json:"is_anonymous"`
	Bits        int    `json:"bits"`
	Message     string `json:"message"`
}

// RedemptionPayload is the subset of
// channel.channel_points_custom_reward_redemption.add an overlay needs.
//
// RedemptionID is the redemption's own id (event.id), distinct from the Twitch
// message id. core-api keys the channel-points-to-coins credit on it. It was
// added after the original contract, so it is omitempty and events stored
// before it existed simply lack it.
type RedemptionPayload struct {
	UserID       string `json:"user_id"`
	UserLogin    string `json:"user_login"`
	UserName     string `json:"user_name"`
	RewardID     string `json:"reward_id"`
	RewardTitle  string `json:"reward_title"`
	RewardCost   int    `json:"reward_cost"`
	UserInput    string `json:"user_input"`
	Status       string `json:"status"`
	RedemptionID string `json:"redemption_id,omitempty"`
}

// PowerUpPayload is the subset of channel.custom_power_up_redemption.add an
// overlay needs. Custom Power-ups are paid with Bits; PowerUpTitle is what the
// overlay dispatches on (like RewardTitle for channel-point redemptions).
type PowerUpPayload struct {
	UserID       string `json:"user_id"`
	UserLogin    string `json:"user_login"`
	UserName     string `json:"user_name"`
	Bits         int    `json:"bits"`
	PowerUpID    string `json:"power_up_id"`
	PowerUpTitle string `json:"power_up_title"`
}

// FollowPayload is the subset of channel.follow (v2) an overlay needs.
// FollowedAt is Twitch's RFC 3339 timestamp, passed through as sent.
type FollowPayload struct {
	UserID     string `json:"user_id"`
	UserLogin  string `json:"user_login"`
	UserName   string `json:"user_name"`
	FollowedAt string `json:"followed_at"`
}

// SubscribePayload is the subset of channel.subscribe an overlay needs. Tier
// is Twitch's "1000", "2000" or "3000". Every gifted recipient also fires one
// of these with IsGift true, alongside the gifter's single KindSubGift, so an
// overlay that celebrates gifts from sub_gift must not count these again.
type SubscribePayload struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
	Tier      string `json:"tier"`
	IsGift    bool   `json:"is_gift"`
}

// SubGiftPayload is the subset of channel.subscription.gift an overlay needs:
// one event per gift batch, from the gifter's side. An anonymous gift carries
// no gifter identity, so the user fields are "" (still present) and
// IsAnonymous is true. Total is the number of subs in this batch.
// CumulativeTotal is the gifter's all-time count in the channel; Twitch sends
// null when the gift is anonymous or the gifter hides it, so it is omitted
// then.
type SubGiftPayload struct {
	UserID          string `json:"user_id"`
	UserLogin       string `json:"user_login"`
	UserName        string `json:"user_name"`
	IsAnonymous     bool   `json:"is_anonymous"`
	Tier            string `json:"tier"`
	Total           int    `json:"total"`
	CumulativeTotal int    `json:"cumulative_total,omitempty"`
}

// ResubPayload is the subset of channel.subscription.message (a resub the
// viewer chose to share in chat) an overlay needs. Message is the plain text
// of event.message (emote positions are dropped). StreakMonths is null from
// Twitch when the viewer does not share their streak, so it is omitted then.
// DurationMonths is the length of the subscription just bought (1 for a
// monthly renewal, more for a multi-month purchase).
type ResubPayload struct {
	UserID           string `json:"user_id"`
	UserLogin        string `json:"user_login"`
	UserName         string `json:"user_name"`
	Tier             string `json:"tier"`
	Message          string `json:"message"`
	CumulativeMonths int    `json:"cumulative_months"`
	StreakMonths     int    `json:"streak_months,omitempty"`
	DurationMonths   int    `json:"duration_months"`
}

// RaidPayload is the subset of an incoming channel.raid an overlay needs: who
// raided the broadcaster and with how many viewers. Raids the broadcaster
// sends to another channel are never subscribed to and are ignored if one
// arrives (see ParseNotification).
type RaidPayload struct {
	FromBroadcasterUserID    string `json:"from_broadcaster_user_id"`
	FromBroadcasterUserLogin string `json:"from_broadcaster_user_login"`
	FromBroadcasterUserName  string `json:"from_broadcaster_user_name"`
	Viewers                  int    `json:"viewers"`
}

// ExtensionPayload is a Bits interaction redeemed through the Twitch Extension
// (a Bits-in-Extensions product purchase), not an EventSub webhook. It reaches
// the relay from the extension's backend endpoint after the signed Bits receipt
// is verified. ProductSKU is what the overlay dispatches on (like PowerUpTitle).
// UserLogin/UserName stay empty: a Bits receipt names the purchaser only by
// numeric id, and identity is not shared by default.
type ExtensionPayload struct {
	UserID      string `json:"user_id,omitempty"`
	UserLogin   string `json:"user_login,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	Bits        int    `json:"bits"`
	ProductSKU  string `json:"product_sku"`
	ProductName string `json:"product_name,omitempty"`
}

// SlotsPayload is a !slots spin the overlay animates. The outcome is already
// decided and paid server-side; the overlay only shows it. This is a contract
// with the overlay client: keep the field names stable.
//
// Result is "win" or "lose". Symbols holds three ids from the fixed set
// cherry, lemon, bell, star, seven, bar (three identical on a win, never three
// identical on a loss). Payout is the gross amount credited on a win (0 on a
// loss); the bet was debited first, so the net change on a win is
// payout - bet. CreatedAt is RFC 3339 in UTC.
type SlotsPayload struct {
	SpinID     string   `json:"spin_id"`
	UserID     string   `json:"user_id"`
	UserLogin  string   `json:"user_login"`
	UserName   string   `json:"user_name"`
	Result     string   `json:"result"`
	Symbols    []string `json:"symbols"`
	Bet        int64    `json:"bet"`
	Payout     int64    `json:"payout"`
	NewBalance int64    `json:"new_balance"`
	UnitName   string   `json:"unit_name"`
	CreatedAt  string   `json:"created_at"`
}

// SlotsMessageIDPrefix namespaces a spin's id in overlay_event.twitch_message_id
// ("slots:<spin_id>"), so the existing (user_id, twitch_message_id) unique
// constraint makes the ingest idempotent per spin.
const SlotsMessageIDPrefix = "slots:"

// RoulettePayload is a !roulette spin the overlay animates. The pocket is
// already decided and the bet already settled server-side; the overlay only
// shows it. This is a contract with the overlay client: keep the field names
// and types stable.
//
// User is the chatter's display name (falling back to the login). BetType is
// "straight", "red", "black", "even" or "odd"; BetValue is "0".."36" for a
// straight bet and equal to BetType otherwise. Pocket is 0..36 and Color is
// "green" (0), "red" or "black". Result is "win" or "loss". Payout is the
// gross amount credited on a win (36x the bet for straight, 2x for the
// others; 0 on a loss); the bet was debited first. CreatedAt is RFC 3339 in
// UTC.
type RoulettePayload struct {
	SpinID     string `json:"spin_id"`
	User       string `json:"user"`
	BetType    string `json:"bet_type"`
	BetValue   string `json:"bet_value"`
	Pocket     int    `json:"pocket"`
	Color      string `json:"color"`
	Result     string `json:"result"`
	Bet        int64  `json:"bet"`
	Payout     int64  `json:"payout"`
	NewBalance int64  `json:"new_balance"`
	UnitName   string `json:"unit_name"`
	CreatedAt  string `json:"created_at"`
}

// RouletteMessageIDPrefix namespaces a roulette spin's id in
// overlay_event.twitch_message_id ("roulette:<spin_id>"), so the
// (user_id, twitch_message_id) unique constraint makes the ingest idempotent
// per spin.
const RouletteMessageIDPrefix = "roulette:"

// Wire protocol, overlay <-> relay.

const (
	// Client -> server.
	MsgHello = "hello"
	MsgAck   = "ack"
	MsgPing  = "ping"

	// Server -> client.
	MsgReady = "ready"
	MsgEvent = "event"
	MsgPong  = "pong"
	// MsgSubscriptions carries the broadcaster's updated enabled_subscription_types
	// whenever the set changes while their overlay is connected
	// (SubscriptionsFrame). It has no seq and is never stored, so it moves no
	// cursor and plays no part in replay. Overlays that only know ready, event
	// and pong ignore the unknown type.
	MsgSubscriptions = "subscriptions"
	// MsgCommand carries one chat command for the connected overlay to perform
	// now (CommandFrame). Like MsgSubscriptions it has no seq, is never stored
	// or replayed, and is ignored by overlays that don't know it.
	MsgCommand = "command"
	// MsgChatActivity carries the channel's current chat activity level
	// (ActivityFrame). Live only, exactly like MsgCommand.
	MsgChatActivity = "chat_activity"
)

// Hello is the first frame the overlay sends. Since is the last seq it durably
// processed; the relay replays everything after it before going live.
type Hello struct {
	Type  string `json:"type"`
	Token string `json:"token"`
	Since int64  `json:"since"`
}

// ClientFrame is any subsequent frame from the overlay.
type ClientFrame struct {
	Type string `json:"type"`
	Seq  int64  `json:"seq,omitempty"`
}

// ServerFrame is anything the relay sends down. Event is set only for
// MsgEvent frames, nested under "event". CommandPayload is set only for
// MsgCommand frames and ActivityPayload only for MsgChatActivity frames. Both
// are embedded, so their fields sit next to "type"; when one is nil
// encoding/json leaves its fields all out. The two must not share a JSON field
// name: encoding/json silently drops a name that two embedded structs both have.
// That is why TS, which both frames carry, is here. TS is when core-api sent the
// frame, RFC 3339 in UTC, and is left out of every other frame type.
//
// EnabledSubscriptionTypes is set only on MsgReady and MsgSubscriptions frames: the
// overlay EventSub subscription types Twitch has confirmed enabled for this
// broadcaster (see EnabledSubscriptions), sorted. When present it is
// authoritative, and it may be an empty list (nivek confirms none). It is a
// pointer so that "absent" and "empty" stay distinct on the wire: the ready
// frame leaves it out while nothing is known for the broadcaster yet (before
// the first reconcile, or when the Twitch id lookup failed), and a
// MsgSubscriptions frame always carries it. Either way an overlay must treat
// a type that is not listed as "not delivered by nivek". Overlays that
// predate it ignore the unknown field.
//
// BroadcasterUserID and BroadcasterUserLogin are set only on MsgReady frames:
// the Twitch identity of the broadcaster the device token belongs to (see
// BroadcasterIdentity), so the overlay can fill its broadcaster id and channel
// settings from nivek. Each is left out when unknown (no Twitch id or login
// on the account, or the lookup failed). Overlays that predate them ignore the
// unknown fields.
type ServerFrame struct {
	Type                     string    `json:"type"`
	BroadcasterUserID        string    `json:"broadcaster_user_id,omitempty"`
	BroadcasterUserLogin     string    `json:"broadcaster_user_login,omitempty"`
	Event                    *Event    `json:"event,omitempty"`
	EnabledSubscriptionTypes *[]string `json:"enabled_subscription_types,omitempty"`
	*CommandPayload
	*ActivityPayload
	TS string `json:"ts,omitempty"`
}

// SubscriptionsFrame builds the MsgSubscriptions frame for types: a sorted
// copy, never nil, so the JSON always carries "enabled_subscription_types" (as []
// when empty).
func SubscriptionsFrame(types []string) ServerFrame {
	return ServerFrame{Type: MsgSubscriptions, EnabledSubscriptionTypes: subscriptionTypes(types)}
}

// BroadcasterIdentity is the Twitch identity of the broadcaster behind a
// device token, as the ready frame reports it. UserID is the Twitch user id
// and UserLogin the lowercase login (the channel name). Either is "" when the
// account has none.
type BroadcasterIdentity struct {
	UserID    string
	UserLogin string
}

// ReadyFrame builds the MsgReady frame. It carries the broadcaster's Twitch
// id and login (each omitted when ""). EnabledSubscriptionTypes carries types
// (a sorted copy, [] when empty) when known is true and is left out otherwise,
// as EnabledSubscriptions.Known reports them.
func ReadyFrame(broadcaster BroadcasterIdentity, types []string, known bool) ServerFrame {
	frame := ServerFrame{
		Type:                 MsgReady,
		BroadcasterUserID:    broadcaster.UserID,
		BroadcasterUserLogin: broadcaster.UserLogin,
	}
	if known {
		frame.EnabledSubscriptionTypes = subscriptionTypes(types)
	}
	return frame
}

// subscriptionTypes returns a sorted, non-nil copy of types for EnabledSubscriptionTypes.
func subscriptionTypes(types []string) *[]string {
	out := make([]string, len(types))
	copy(out, types)
	sort.Strings(out)
	return &out
}
