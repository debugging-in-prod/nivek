package overlayrelay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchsig"
)

// Signature verification itself is tested in the twitchsig package, which now
// owns it. These tests cover the relay's own concerns: staleness, parsing, and
// challenge extraction.

func TestIsStale(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		timestamp string
		want      bool
	}{
		{"fresh", now.Format(time.RFC3339Nano), false},
		{"just inside window", now.Add(-9 * time.Minute).Format(time.RFC3339Nano), false},
		{"replayed", now.Add(-30 * time.Minute).Format(time.RFC3339Nano), true},
		{"future skew beyond window", now.Add(30 * time.Minute).Format(time.RFC3339Nano), true},
		{"unparseable", "not-a-timestamp", true},
		{"absent", "", true},
	}

	for _, tc := range tests {
		h := http.Header{}
		if tc.timestamp != "" {
			h.Set(twitchsig.HeaderMessageTimestamp, tc.timestamp)
		}
		if got := IsStale(h, now, MaxMessageAge); got != tc.want {
			t.Errorf("%s: IsStale = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseNotificationCheer(t *testing.T) {
	body := `{
		"subscription": {"type":"channel.cheer","condition":{"broadcaster_user_id":"443367221"}},
		"event": {"user_id":"1234","user_login":"cheerer","user_name":"Cheerer",
		          "is_anonymous":false,"bits":500,"message":"Cheer500 nuke"}
	}`
	header := http.Header{}
	header.Set(twitchsig.HeaderMessageID, "msg-cheer")

	in, err := ParseNotification(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseNotification: %v", err)
	}
	if in.Kind != KindCheer {
		t.Fatalf("kind = %q, want %q", in.Kind, KindCheer)
	}
	if in.BroadcasterUserID != "443367221" {
		t.Fatalf("broadcaster = %q", in.BroadcasterUserID)
	}
	if in.TwitchMessageID != "msg-cheer" {
		t.Fatalf("message id = %q", in.TwitchMessageID)
	}

	var payload CheerPayload
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatalf("payload did not round trip: %v", err)
	}
	if payload.Bits != 500 || payload.Message != "Cheer500 nuke" || payload.UserLogin != "cheerer" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}

func TestParseNotificationAnonymousCheer(t *testing.T) {
	// Anonymous cheers carry no identity at all. The overlay must still be able
	// to act on them, so parsing has to survive the missing fields.
	body := `{
		"subscription": {"type":"channel.cheer","condition":{"broadcaster_user_id":"443367221"}},
		"event": {"is_anonymous":true,"bits":100,"message":"Cheer100"}
	}`
	header := http.Header{}
	header.Set(twitchsig.HeaderMessageID, "msg-anon")

	in, err := ParseNotification(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseNotification: %v", err)
	}

	var payload CheerPayload
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatalf("payload did not round trip: %v", err)
	}
	if !payload.IsAnonymous || payload.Bits != 100 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if payload.UserLogin != "" || payload.UserID != "" {
		t.Fatalf("anonymous cheer carried identity: %+v", payload)
	}
}

func TestParseNotificationRedemption(t *testing.T) {
	body := `{
		"subscription": {"type":"channel.channel_points_custom_reward_redemption.add",
		                 "condition":{"broadcaster_user_id":"443367221"}},
		"event": {"user_id":"99","user_login":"viewer","user_name":"Viewer",
		          "user_input":"go on then","status":"unfulfilled",
		          "reward":{"id":"r1","title":"Granades!","cost":250}}
	}`
	header := http.Header{}
	header.Set(twitchsig.HeaderMessageID, "msg-redeem")

	in, err := ParseNotification(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseNotification: %v", err)
	}
	if in.Kind != KindRedemption {
		t.Fatalf("kind = %q", in.Kind)
	}

	var payload RedemptionPayload
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatalf("payload did not round trip: %v", err)
	}
	if payload.RewardTitle != "Granades!" || payload.RewardCost != 250 || payload.UserInput != "go on then" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	// No event.id in this body: the additive field must stay off the wire so
	// the payload is byte-for-byte what overlays saw before it existed.
	if strings.Contains(string(in.Payload), "redemption_id") {
		t.Fatalf("empty redemption_id was serialised: %s", in.Payload)
	}
}

func TestParseNotificationRedemptionCarriesRedemptionID(t *testing.T) {
	body := `{
		"subscription": {"type":"channel.channel_points_custom_reward_redemption.add",
		                 "condition":{"broadcaster_user_id":"443367221"}},
		"event": {"id":"17fa2df1-ad76-4804-bfa5-a40ef63efe63",
		          "user_id":"99","user_login":"viewer","user_name":"Viewer",
		          "user_input":"","status":"unfulfilled",
		          "reward":{"id":"r1","title":"Coins","cost":100}}
	}`
	header := http.Header{}
	header.Set(twitchsig.HeaderMessageID, "msg-redeem-2")

	in, err := ParseNotification(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseNotification: %v", err)
	}
	var payload RedemptionPayload
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatalf("payload did not round trip: %v", err)
	}
	if payload.RedemptionID != "17fa2df1-ad76-4804-bfa5-a40ef63efe63" {
		t.Fatalf("redemption id = %q", payload.RedemptionID)
	}
	if payload.RewardID != "r1" || payload.RewardCost != 100 || payload.Status != "unfulfilled" || payload.UserID != "99" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if !strings.Contains(string(in.Payload), `"redemption_id":"17fa2df1-ad76-4804-bfa5-a40ef63efe63"`) {
		t.Fatalf("redemption_id missing from wire payload: %s", in.Payload)
	}
}

func TestParseNotificationPowerUp(t *testing.T) {
	// Real channel.custom_power_up_redemption.add event captured from a live
	// redemption 2026-08-30: identity + bits nest under "custom_power_up".
	body := `{
		"subscription": {"type":"channel.custom_power_up_redemption.add",
		                 "condition":{"broadcaster_user_id":"150996923"}},
		"event": {"broadcaster_user_id":"150996923","user_id":"150996923",
		          "user_login":"timallenfanclubofficial","user_name":"timallenfanclubofficial",
		          "user_input":"","status":"fulfilled",
		          "custom_power_up":{"id":"9a27544d","title":"Fake Beans","bits":30,"prompt":""}}
	}`
	header := http.Header{}
	header.Set(twitchsig.HeaderMessageID, "msg-powerup")

	in, err := ParseNotification(header, []byte(body))
	if err != nil {
		t.Fatalf("ParseNotification: %v", err)
	}
	if in.Kind != KindPowerUp {
		t.Fatalf("kind = %q", in.Kind)
	}

	var payload PowerUpPayload
	if err := json.Unmarshal(in.Payload, &payload); err != nil {
		t.Fatalf("payload did not round trip: %v", err)
	}
	if payload.PowerUpTitle != "Fake Beans" || payload.PowerUpID != "9a27544d" || payload.Bits != 30 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if payload.UserLogin != "timallenfanclubofficial" {
		t.Fatalf("user not parsed: %+v", payload)
	}
}

func TestParseNotificationRejects(t *testing.T) {
	withID := func() http.Header {
		h := http.Header{}
		h.Set(twitchsig.HeaderMessageID, "msg-1")
		return h
	}

	t.Run("unsupported type is distinguishable", func(t *testing.T) {
		body := `{"subscription":{"type":"channel.ban","condition":{"broadcaster_user_id":"1"}},"event":{}}`
		_, err := ParseNotification(withID(), []byte(body))
		if !errors.Is(err, ErrUnsupportedType) {
			t.Fatalf("err = %v, want ErrUnsupportedType", err)
		}
	})

	t.Run("missing message id", func(t *testing.T) {
		body := `{"subscription":{"type":"channel.cheer","condition":{"broadcaster_user_id":"1"}},"event":{}}`
		if _, err := ParseNotification(http.Header{}, []byte(body)); err == nil {
			t.Fatal("accepted a notification with no message id")
		}
	})

	t.Run("missing broadcaster", func(t *testing.T) {
		body := `{"subscription":{"type":"channel.cheer","condition":{}},"event":{}}`
		if _, err := ParseNotification(withID(), []byte(body)); err == nil {
			t.Fatal("accepted a notification with no broadcaster_user_id")
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		if _, err := ParseNotification(withID(), []byte("{not json")); err == nil {
			t.Fatal("accepted malformed json")
		}
	})
}

// The bodies below are Twitch's documented webhook notification samples for
// each type
// (https://dev.twitch.tv/docs/eventsub/eventsub-reference/), trimmed of
// transport and timestamps the parser ignores.
func TestParseNotificationAudienceEvents(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantKind    Kind
		broadcaster string
		// wantPayload is the exact wire payload: field set, order and
		// omitempty behaviour are the contract with the overlay.
		wantPayload string
	}{
		{
			name: "follow v2",
			body: `{
				"subscription": {"id":"f1c2a387-161a-49f9-a165-0f21d7a4e1c4","type":"channel.follow","version":"2",
				                 "status":"enabled","cost":0,
				                 "condition":{"broadcaster_user_id":"1337","moderator_user_id":"1337"}},
				"event": {"user_id":"1234","user_login":"cool_user","user_name":"Cool_User",
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "followed_at":"2020-07-15T18:16:11.17106713Z"}
			}`,
			wantKind:    KindFollow,
			broadcaster: "1337",
			wantPayload: `{"user_id":"1234","user_login":"cool_user","user_name":"Cool_User","followed_at":"2020-07-15T18:16:11.17106713Z"}`,
		},
		{
			name: "subscribe",
			body: `{
				"subscription": {"type":"channel.subscribe","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":"1234","user_login":"cool_user","user_name":"Cool_User",
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "tier":"1000","is_gift":false}
			}`,
			wantKind:    KindSubscribe,
			broadcaster: "1337",
			wantPayload: `{"user_id":"1234","user_login":"cool_user","user_name":"Cool_User","tier":"1000","is_gift":false}`,
		},
		{
			name: "subscribe from a gift (recipient side)",
			body: `{
				"subscription": {"type":"channel.subscribe","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":"5678","user_login":"lucky_user","user_name":"Lucky_User",
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "tier":"2000","is_gift":true}
			}`,
			wantKind:    KindSubscribe,
			broadcaster: "1337",
			wantPayload: `{"user_id":"5678","user_login":"lucky_user","user_name":"Lucky_User","tier":"2000","is_gift":true}`,
		},
		{
			name: "sub gift",
			body: `{
				"subscription": {"type":"channel.subscription.gift","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":"1234","user_login":"cool_user","user_name":"Cool_User",
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "total":2,"tier":"1000","cumulative_total":284,"is_anonymous":false}
			}`,
			wantKind:    KindSubGift,
			broadcaster: "1337",
			wantPayload: `{"user_id":"1234","user_login":"cool_user","user_name":"Cool_User","is_anonymous":false,"tier":"1000","total":2,"cumulative_total":284}`,
		},
		{
			// Anonymous gifts send null gifter fields and a null
			// cumulative_total: identity stays present but empty, and
			// cumulative_total is omitted.
			name: "anonymous sub gift",
			body: `{
				"subscription": {"type":"channel.subscription.gift","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":null,"user_login":null,"user_name":null,
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "total":5,"tier":"3000","cumulative_total":null,"is_anonymous":true}
			}`,
			wantKind:    KindSubGift,
			broadcaster: "1337",
			wantPayload: `{"user_id":"","user_login":"","user_name":"","is_anonymous":true,"tier":"3000","total":5}`,
		},
		{
			name: "resub message",
			body: `{
				"subscription": {"type":"channel.subscription.message","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":"1234","user_login":"cool_user","user_name":"Cool_User",
				          "broadcaster_user_id":"1337","broadcaster_user_login":"cooler_user","broadcaster_user_name":"Cooler_User",
				          "tier":"1000",
				          "message":{"text":"Love the stream! FevziGG","emotes":[{"begin":23,"end":30,"id":"302976485"}]},
				          "cumulative_months":15,"streak_months":1,"duration_months":6}
			}`,
			wantKind:    KindResub,
			broadcaster: "1337",
			wantPayload: `{"user_id":"1234","user_login":"cool_user","user_name":"Cool_User","tier":"1000","message":"Love the stream! FevziGG","cumulative_months":15,"streak_months":1,"duration_months":6}`,
		},
		{
			// streak_months is null when the viewer does not share it.
			name: "resub message without shared streak",
			body: `{
				"subscription": {"type":"channel.subscription.message","version":"1","condition":{"broadcaster_user_id":"1337"}},
				"event": {"user_id":"1234","user_login":"cool_user","user_name":"Cool_User",
				          "tier":"2000","message":{"text":"","emotes":null},
				          "cumulative_months":3,"streak_months":null,"duration_months":1}
			}`,
			wantKind:    KindResub,
			broadcaster: "1337",
			wantPayload: `{"user_id":"1234","user_login":"cool_user","user_name":"Cool_User","tier":"2000","message":"","cumulative_months":3,"duration_months":1}`,
		},
		{
			// The incoming-raid condition has to_broadcaster_user_id and no
			// broadcaster_user_id; the log is keyed on the raided channel.
			name: "incoming raid",
			body: `{
				"subscription": {"type":"channel.raid","version":"1","condition":{"to_broadcaster_user_id":"1337"}},
				"event": {"from_broadcaster_user_id":"1234","from_broadcaster_user_login":"cool_user","from_broadcaster_user_name":"Cool_User",
				          "to_broadcaster_user_id":"1337","to_broadcaster_user_login":"cooler_user","to_broadcaster_user_name":"Cooler_User",
				          "viewers":9001}
			}`,
			wantKind:    KindRaid,
			broadcaster: "1337",
			wantPayload: `{"from_broadcaster_user_id":"1234","from_broadcaster_user_login":"cool_user","from_broadcaster_user_name":"Cool_User","viewers":9001}`,
		},
		{
			// Twitch lists both keys on raid conditions, the unused one empty.
			name: "incoming raid with empty from_broadcaster_user_id in condition",
			body: `{
				"subscription": {"type":"channel.raid","version":"1",
				                 "condition":{"from_broadcaster_user_id":"","to_broadcaster_user_id":"1337"}},
				"event": {"from_broadcaster_user_id":"1234","from_broadcaster_user_login":"cool_user","from_broadcaster_user_name":"Cool_User",
				          "to_broadcaster_user_id":"1337","viewers":3}
			}`,
			wantKind:    KindRaid,
			broadcaster: "1337",
			wantPayload: `{"from_broadcaster_user_id":"1234","from_broadcaster_user_login":"cool_user","from_broadcaster_user_name":"Cool_User","viewers":3}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			header.Set(twitchsig.HeaderMessageID, "msg-"+tc.name)
			in, err := ParseNotification(header, []byte(tc.body))
			if err != nil {
				t.Fatalf("ParseNotification: %v", err)
			}
			if in.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", in.Kind, tc.wantKind)
			}
			if in.BroadcasterUserID != tc.broadcaster {
				t.Fatalf("broadcaster = %q, want %q", in.BroadcasterUserID, tc.broadcaster)
			}
			if in.TwitchMessageID != "msg-"+tc.name {
				t.Fatalf("message id = %q", in.TwitchMessageID)
			}
			if string(in.Payload) != tc.wantPayload {
				t.Fatalf("payload =\n  %s\nwant\n  %s", in.Payload, tc.wantPayload)
			}
		})
	}
}

func TestParseNotificationAudienceRejects(t *testing.T) {
	withID := func() http.Header {
		h := http.Header{}
		h.Set(twitchsig.HeaderMessageID, "msg-1")
		return h
	}

	tests := []struct {
		name   string
		header http.Header
		body   string
		// unsupported: the error must be ErrUnsupportedType (acknowledged,
		// never retried); otherwise it must be a plain parse error.
		unsupported bool
	}{
		{
			// Outgoing raids (the broadcaster raiding someone else) are
			// ignored: the relay never subscribes to them, and the overlay
			// should not celebrate the streamer leaving.
			name:        "outgoing raid is ignored",
			header:      withID(),
			body:        `{"subscription":{"type":"channel.raid","condition":{"from_broadcaster_user_id":"1337","to_broadcaster_user_id":""}},"event":{"from_broadcaster_user_id":"1337","to_broadcaster_user_id":"1234","viewers":10}}`,
			unsupported: true,
		},
		{
			name:   "raid with no to/from broadcaster",
			header: withID(),
			body:   `{"subscription":{"type":"channel.raid","condition":{}},"event":{"viewers":10}}`,
		},
		{
			// broadcaster_user_id is not accepted in place of
			// to_broadcaster_user_id for raids.
			name:   "raid keyed on broadcaster_user_id",
			header: withID(),
			body:   `{"subscription":{"type":"channel.raid","condition":{"broadcaster_user_id":"1337"}},"event":{"viewers":10}}`,
		},
		{
			// ...and to_broadcaster_user_id does not stand in for
			// broadcaster_user_id on any other type.
			name:   "follow keyed on to_broadcaster_user_id",
			header: withID(),
			body:   `{"subscription":{"type":"channel.follow","condition":{"to_broadcaster_user_id":"1337"}},"event":{"user_id":"1"}}`,
		},
		{
			name:   "raid missing message id",
			header: http.Header{},
			body:   `{"subscription":{"type":"channel.raid","condition":{"to_broadcaster_user_id":"1337"}},"event":{"viewers":10}}`,
		},
		{
			name:   "follow missing broadcaster",
			header: withID(),
			body:   `{"subscription":{"type":"channel.follow","condition":{"moderator_user_id":"1337"}},"event":{"user_id":"1"}}`,
		},
		{
			name:   "subscribe missing message id",
			header: http.Header{},
			body:   `{"subscription":{"type":"channel.subscribe","condition":{"broadcaster_user_id":"1337"}},"event":{"user_id":"1"}}`,
		},
		{
			name:   "sub gift missing broadcaster",
			header: withID(),
			body:   `{"subscription":{"type":"channel.subscription.gift","condition":{}},"event":{"total":1}}`,
		},
		{
			name:   "resub missing broadcaster",
			header: withID(),
			body:   `{"subscription":{"type":"channel.subscription.message","condition":{}},"event":{"cumulative_months":2}}`,
		},
		{
			name:   "resub with malformed event",
			header: withID(),
			body:   `{"subscription":{"type":"channel.subscription.message","condition":{"broadcaster_user_id":"1337"}},"event":{"message":"not an object"}}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNotification(tc.header, []byte(tc.body))
			if err == nil {
				t.Fatal("accepted")
			}
			if got := errors.Is(err, ErrUnsupportedType); got != tc.unsupported {
				t.Fatalf("errors.Is(err, ErrUnsupportedType) = %v, want %v (err = %v)", got, tc.unsupported, err)
			}
		})
	}

	if !errors.Is(ErrOutgoingRaid, ErrUnsupportedType) {
		t.Fatal("ErrOutgoingRaid must wrap ErrUnsupportedType so the handler acknowledges it")
	}
}

func TestChallenge(t *testing.T) {
	got, err := Challenge([]byte(`{"challenge":"abc123","subscription":{"type":"channel.cheer"}}`))
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	if got != "abc123" {
		t.Fatalf("challenge = %q, want abc123", got)
	}

	if _, err := Challenge([]byte(`{"subscription":{}}`)); err == nil {
		t.Fatal("accepted a verification request with no challenge")
	}
}
