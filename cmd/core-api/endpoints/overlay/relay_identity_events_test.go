package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const testBroadcasterID = "443367221"

// The ready frame names the token's broadcaster (Twitch id and login) after
// the backlog, alongside enabled_subscription_types, and the hello -> backlog
// -> ready order is unchanged.
func TestConnectReadyFrameCarriesBroadcasterIdentity(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	enabled.Set(testBroadcasterID, overlayrelay.SubTypeCheer, true)
	backlog := []overlayrelay.Event{{Seq: 1, TwitchMessageId: "m1", Kind: overlayrelay.KindCheer, Payload: json.RawMessage(`{}`)}}

	for name, tc := range map[string]struct {
		relay   *fakeConnectRelay
		enabled *overlayrelay.EnabledSubscriptions
		want    string
	}{
		"id, login and types": {
			&fakeConnectRelay{backlog: backlog, twitchID: testBroadcasterID, twitchLogin: "streamer"}, enabled,
			`{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"streamer","enabled_subscription_types":["channel.cheer"]}`,
		},
		"tracking not wired": {
			&fakeConnectRelay{backlog: backlog, twitchID: testBroadcasterID, twitchLogin: "streamer"}, nil,
			`{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"streamer"}`,
		},
		"account has no login": {
			&fakeConnectRelay{backlog: backlog, twitchID: testBroadcasterID}, nil,
			`{"type":"ready","broadcaster_user_id":"443367221"}`,
		},
		// A failed lookup leaves every optional field out: the plain frame
		// older overlays already parse, and the connection carries on.
		"lookup failure": {
			&fakeConnectRelay{backlog: backlog, twitchID: testBroadcasterID, twitchLogin: "streamer", twitchErr: errors.New("db down")}, enabled,
			`{"type":"ready"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			conn, ctx := dialConnectEnabled(t, tc.relay, tc.enabled, 0)
			first := readFrames(t, ctx, conn, 1, 2*time.Second)
			if got := frameSummary(first); got != "event:cheer" {
				t.Fatalf("first frame = %s, want the backlog cheer", got)
			}
			if got := readRaw(t, ctx, conn); got != tc.want {
				t.Fatalf("ready = %s\nwant    %s", got, tc.want)
			}
		})
	}
}

// memIngester is a durable log in memory: it dedupes on the Twitch message id
// like the (user_id, twitch_message_id) unique constraint and assigns a
// per-user seq, so the webhook -> log -> registry path can be driven end to
// end without Postgres.
type memIngester struct {
	mu     sync.Mutex
	byID   map[string]overlayrelay.Event
	events []overlayrelay.Event
}

func (m *memIngester) Ingest(in overlayrelay.Incoming) (overlayrelay.Event, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byID == nil {
		m.byID = map[string]overlayrelay.Event{}
	}
	if e, ok := m.byID[in.TwitchMessageID]; ok {
		return e, false, nil
	}
	e := overlayrelay.Event{
		UserId:          7, // fakeConnectRelay's device user
		Seq:             int64(len(m.events) + 1),
		TwitchMessageId: in.TwitchMessageID,
		Kind:            in.Kind,
		Payload:         in.Payload,
		CreatedAt:       connectTestNow,
	}
	m.byID[in.TwitchMessageID] = e
	m.events = append(m.events, e)
	return e, true, nil
}

func (m *memIngester) IngestWith(in overlayrelay.Incoming, _ overlayrelay.Effect) (overlayrelay.IngestResult, error) {
	e, isNew, err := m.Ingest(in)
	return overlayrelay.IngestResult{Event: e, IsNew: isNew}, err
}

func (m *memIngester) HasActiveDevice(string) (bool, error) { return true, nil }

// relayDelivery is one webhook delivery: a Twitch message id and its body.
type relayDelivery struct {
	messageID, subType, body string
}

func notificationBody(subType, condition, event string) string {
	return fmt.Sprintf(`{"subscription":{"type":%q,"condition":%s},"event":%s}`, subType, condition, event)
}

var broadcasterCondition = `{"broadcaster_user_id":"` + testBroadcasterID + `"}`

// giftedSubBody is one gifted recipient's channel.subscribe. Two gifts to the
// same viewer have identical bodies; only the message id tells them apart.
var giftedSubBody = notificationBody(overlayrelay.SubTypeSubscribe, broadcasterCondition,
	`{"user_id":"55","user_login":"lucky","user_name":"Lucky","broadcaster_user_id":"443367221","tier":"1000","is_gift":true}`)

// raidBody is an incoming raid; the same raider raiding twice sends the same
// body under two message ids.
var raidBody = notificationBody(overlayrelay.SubTypeRaid, `{"to_broadcaster_user_id":"`+testBroadcasterID+`"}`,
	`{"from_broadcaster_user_id":"9","from_broadcaster_user_login":"raider","from_broadcaster_user_name":"Raider","to_broadcaster_user_id":"443367221","viewers":42}`)

var cheerDeliveryBody = notificationBody(overlayrelay.SubTypeCheer, broadcasterCondition,
	`{"user_id":"99","user_login":"viewer","user_name":"Viewer","is_anonymous":false,"bits":500,"message":"Cheer500 nuke"}`)

// All seven event kinds -- cheer, channel point redemption, follow, sub, gift
// sub, resub and raid -- travel webhook -> durable log -> registry -> the
// overlay's websocket, each as an "event" frame whose id is the Twitch
// message id. A Twitch retry (same message id) is stored and pushed once;
// repeated real events with identical content (two gifts to one viewer, one
// raider twice) arrive under their own ids and are all delivered.
func TestRelayDeliversAllSevenEventKinds(t *testing.T) {
	t.Parallel()
	registry := overlayrelay.NewRegistry()
	conn, ctx := dialConnectWith(t, &fakeConnectRelay{twitchID: testBroadcasterID, twitchLogin: "streamer"}, registry, nil, 0)

	// The connection is registered before ready is written, so once ready is
	// read every push below reaches it live.
	if got, want := readRaw(t, ctx, conn), `{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"streamer"}`; got != want {
		t.Fatalf("ready = %s\nwant    %s", got, want)
	}

	deliveries := []relayDelivery{
		{"msg-cheer", overlayrelay.SubTypeCheer, cheerDeliveryBody},
		{"msg-redemption", overlayrelay.SubTypeRedemption, notificationBody(overlayrelay.SubTypeRedemption, broadcasterCondition,
			`{"id":"redemption-17","user_id":"99","user_login":"viewer","user_name":"Viewer","user_input":"hello","status":"unfulfilled",
			  "reward":{"id":"reward-1","title":"Hydrate","cost":250}}`)},
		{"msg-follow", overlayrelay.SubTypeFollow, notificationBody(overlayrelay.SubTypeFollow,
			`{"broadcaster_user_id":"443367221","moderator_user_id":"443367221"}`,
			`{"user_id":"12","user_login":"newfan","user_name":"NewFan","followed_at":"2026-12-20T10:00:00.123456Z"}`)},
		{"msg-sub", overlayrelay.SubTypeSubscribe, notificationBody(overlayrelay.SubTypeSubscribe, broadcasterCondition,
			`{"user_id":"13","user_login":"subber","user_name":"Subber","tier":"2000","is_gift":false}`)},
		{"msg-gift", overlayrelay.SubTypeSubGift, notificationBody(overlayrelay.SubTypeSubGift, broadcasterCondition,
			`{"user_id":"14","user_login":"gifter","user_name":"Gifter","total":2,"tier":"1000","cumulative_total":10,"is_anonymous":false}`)},
		{"msg-gift-recipient-1", overlayrelay.SubTypeSubscribe, giftedSubBody},
		{"msg-gift-recipient-2", overlayrelay.SubTypeSubscribe, giftedSubBody},
		{"msg-resub", overlayrelay.SubTypeResub, notificationBody(overlayrelay.SubTypeResub, broadcasterCondition,
			`{"user_id":"15","user_login":"loyal","user_name":"Loyal","tier":"3000","message":{"text":"year two","emotes":[]},
			  "cumulative_months":24,"streak_months":12,"duration_months":1}`)},
		{"msg-raid-1", overlayrelay.SubTypeRaid, raidBody},
		{"msg-raid-2", overlayrelay.SubTypeRaid, raidBody},
		// Twitch retrying the cheer: same message id, must not be pushed again.
		{"msg-cheer", overlayrelay.SubTypeCheer, cheerDeliveryBody},
	}

	log := &memIngester{}
	h := eventSubHandler(func() (string, bool) { return testEventSubSecret, true }, quietLogger(), log, registry, overlayrelay.NewKeyedMutex(), nil, nil)
	for _, d := range deliveries {
		rec := httptest.NewRecorder()
		if err := h(echo.New().NewContext(signedRequest(d.messageID, d.subType, d.body), rec)); err != nil {
			t.Fatalf("%s: handler error: %v", d.messageID, err)
		}
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: status = %d, want 204", d.messageID, rec.Code)
		}
	}

	want := []struct {
		id   string
		kind overlayrelay.Kind
	}{
		{"msg-cheer", overlayrelay.KindCheer},
		{"msg-redemption", overlayrelay.KindRedemption},
		{"msg-follow", overlayrelay.KindFollow},
		{"msg-sub", overlayrelay.KindSubscribe},
		{"msg-gift", overlayrelay.KindSubGift},
		{"msg-gift-recipient-1", overlayrelay.KindSubscribe},
		{"msg-gift-recipient-2", overlayrelay.KindSubscribe},
		{"msg-resub", overlayrelay.KindResub},
		{"msg-raid-1", overlayrelay.KindRaid},
		{"msg-raid-2", overlayrelay.KindRaid},
	}
	frames := readFrames(t, ctx, conn, len(want), 2*time.Second)
	if len(frames) != len(want) {
		t.Fatalf("got %d frames (%s), want %d", len(frames), frameSummary(frames), len(want))
	}
	byID := map[string]overlayrelay.Event{}
	for i, f := range frames {
		if f.Type != overlayrelay.MsgEvent || f.Event == nil {
			t.Fatalf("frame %d = %+v, want an event frame", i, f)
		}
		e := *f.Event
		if e.TwitchMessageId != want[i].id || e.Kind != want[i].kind || e.Seq != int64(i+1) {
			t.Fatalf("frame %d = seq %d id %q kind %s, want seq %d id %q kind %s", i, e.Seq, e.TwitchMessageId, e.Kind, i+1, want[i].id, want[i].kind)
		}
		if f.BroadcasterUserID != "" || f.BroadcasterUserLogin != "" || f.EnabledSubscriptionTypes != nil {
			t.Fatalf("event frame %d carries ready-only fields: %+v", i, f)
		}
		byID[e.TwitchMessageId] = e
	}
	if len(log.events) != len(want) {
		t.Fatalf("log holds %d events, want %d (the retry must be stored once)", len(log.events), len(want))
	}

	decode := func(id string, into any) {
		t.Helper()
		if err := json.Unmarshal(byID[id].Payload, into); err != nil {
			t.Fatalf("%s payload %s: %v", id, byID[id].Payload, err)
		}
	}

	var cheer overlayrelay.CheerPayload
	decode("msg-cheer", &cheer)
	if cheer != (overlayrelay.CheerPayload{UserID: "99", UserLogin: "viewer", UserName: "Viewer", Bits: 500, Message: "Cheer500 nuke"}) {
		t.Errorf("cheer = %+v", cheer)
	}

	var redemption overlayrelay.RedemptionPayload
	decode("msg-redemption", &redemption)
	if redemption != (overlayrelay.RedemptionPayload{UserID: "99", UserLogin: "viewer", UserName: "Viewer", RewardID: "reward-1",
		RewardTitle: "Hydrate", RewardCost: 250, UserInput: "hello", Status: "unfulfilled", RedemptionID: "redemption-17"}) {
		t.Errorf("redemption = %+v", redemption)
	}

	var follow overlayrelay.FollowPayload
	decode("msg-follow", &follow)
	if follow != (overlayrelay.FollowPayload{UserID: "12", UserLogin: "newfan", UserName: "NewFan", FollowedAt: "2026-12-20T10:00:00.123456Z"}) {
		t.Errorf("follow = %+v", follow)
	}

	var sub overlayrelay.SubscribePayload
	decode("msg-sub", &sub)
	if sub != (overlayrelay.SubscribePayload{UserID: "13", UserLogin: "subber", UserName: "Subber", Tier: "2000"}) {
		t.Errorf("sub = %+v", sub)
	}

	var gift overlayrelay.SubGiftPayload
	decode("msg-gift", &gift)
	if gift != (overlayrelay.SubGiftPayload{UserID: "14", UserLogin: "gifter", UserName: "Gifter", Tier: "1000", Total: 2, CumulativeTotal: 10}) {
		t.Errorf("sub_gift = %+v", gift)
	}

	wantRecipient := overlayrelay.SubscribePayload{UserID: "55", UserLogin: "lucky", UserName: "Lucky", Tier: "1000", IsGift: true}
	for _, id := range []string{"msg-gift-recipient-1", "msg-gift-recipient-2"} {
		var r overlayrelay.SubscribePayload
		decode(id, &r)
		if r != wantRecipient {
			t.Errorf("%s = %+v, want %+v", id, r, wantRecipient)
		}
	}

	var resub overlayrelay.ResubPayload
	decode("msg-resub", &resub)
	if resub != (overlayrelay.ResubPayload{UserID: "15", UserLogin: "loyal", UserName: "Loyal", Tier: "3000", Message: "year two",
		CumulativeMonths: 24, StreakMonths: 12, DurationMonths: 1}) {
		t.Errorf("resub = %+v", resub)
	}

	wantRaid := overlayrelay.RaidPayload{FromBroadcasterUserID: "9", FromBroadcasterUserLogin: "raider", FromBroadcasterUserName: "Raider", Viewers: 42}
	for _, id := range []string{"msg-raid-1", "msg-raid-2"} {
		var r overlayrelay.RaidPayload
		decode(id, &r)
		if r != wantRaid {
			t.Errorf("%s = %+v, want %+v", id, r, wantRaid)
		}
	}
}

// An overlay that was offline gets all seven kinds from the log on connect,
// in seq order and before ready, with the same ids it would have seen live.
func TestRelayReplaysAllSevenEventKinds(t *testing.T) {
	t.Parallel()
	kinds := []overlayrelay.Kind{
		overlayrelay.KindCheer, overlayrelay.KindRedemption, overlayrelay.KindFollow, overlayrelay.KindSubscribe,
		overlayrelay.KindSubGift, overlayrelay.KindResub, overlayrelay.KindRaid,
	}
	var backlog []overlayrelay.Event
	for i, k := range kinds {
		backlog = append(backlog, overlayrelay.Event{Seq: int64(i + 1), TwitchMessageId: "msg-" + string(k), Kind: k, Payload: json.RawMessage(`{}`)})
	}

	conn, ctx := dialConnect(t, &fakeConnectRelay{backlog: backlog, twitchID: testBroadcasterID, twitchLogin: "streamer"}, 0)
	frames := readFrames(t, ctx, conn, len(kinds)+1, 2*time.Second)
	if got, want := frameSummary(frames), "event:cheer,event:redemption,event:follow,event:subscribe,event:sub_gift,event:resub,event:raid,ready"; got != want {
		t.Fatalf("frames = %s\nwant     %s", got, want)
	}
	for i, k := range kinds {
		if e := frames[i].Event; e.Seq != int64(i+1) || e.TwitchMessageId != "msg-"+string(k) {
			t.Fatalf("replayed %d = %+v", i, e)
		}
	}
	ready := frames[len(kinds)]
	if ready.BroadcasterUserID != testBroadcasterID || ready.BroadcasterUserLogin != "streamer" {
		t.Fatalf("ready = %+v", ready)
	}
}
