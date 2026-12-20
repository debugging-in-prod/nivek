package overlayrelay

import (
	"encoding/json"
	"testing"
)

// The ready frame names the broadcaster the device token belongs to, as two
// additive fields next to the existing ones. Each is left out when unknown,
// so a frame with no identity is byte-for-byte what it was before.
func TestReadyFrameBroadcasterIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		broadcaster BroadcasterIdentity
		types       []string
		known       bool
		want        string
	}{
		"identity and confirmed types": {
			BroadcasterIdentity{UserID: "443367221", UserLogin: "timallenfanclubofficial"},
			[]string{SubTypeRaid, SubTypeCheer}, true,
			`{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"timallenfanclubofficial","enabled_subscription_types":["channel.cheer","channel.raid"]}`,
		},
		"identity, types unknown": {
			BroadcasterIdentity{UserID: "443367221", UserLogin: "timallenfanclubofficial"}, nil, false,
			`{"type":"ready","broadcaster_user_id":"443367221","broadcaster_user_login":"timallenfanclubofficial"}`,
		},
		"identity, none confirmed": {
			BroadcasterIdentity{UserID: "1", UserLogin: "a"}, nil, true,
			`{"type":"ready","broadcaster_user_id":"1","broadcaster_user_login":"a","enabled_subscription_types":[]}`,
		},
		"id only":    {BroadcasterIdentity{UserID: "1"}, nil, false, `{"type":"ready","broadcaster_user_id":"1"}`},
		"login only": {BroadcasterIdentity{UserLogin: "a"}, nil, false, `{"type":"ready","broadcaster_user_login":"a"}`},
		"unknown":    {BroadcasterIdentity{}, nil, false, `{"type":"ready"}`},
	} {
		raw, err := json.Marshal(ReadyFrame(tc.broadcaster, tc.types, tc.known))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: ready = %s\nwant    %s", name, raw, tc.want)
		}
	}
}

// Only ready carries the identity: event, pong and subscriptions frames are
// unchanged on the wire.
func TestOtherFramesCarryNoBroadcasterIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		frame ServerFrame
		want  string
	}{
		"pong":          {ServerFrame{Type: MsgPong}, `{"type":"pong"}`},
		"subscriptions": {SubscriptionsFrame([]string{SubTypeRaid}), `{"type":"subscriptions","enabled_subscription_types":["channel.raid"]}`},
		"event": {
			ServerFrame{Type: MsgEvent, Event: &Event{Seq: 4, TwitchMessageId: "m-4", Kind: KindRaid, Payload: json.RawMessage(`{"viewers":3}`)}},
			`{"type":"event","event":{"seq":4,"id":"m-4","kind":"raid","data":{"viewers":3},"ts":"0001-01-01T00:00:00Z"}}`,
		},
	} {
		raw, err := json.Marshal(tc.frame)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: frame = %s\nwant    %s", name, raw, tc.want)
		}
	}
}

// An overlay built before the identity fields decodes the new ready frame
// without error and sees exactly the fields it knew about; a new overlay reads
// the identity back.
func TestReadyFrameIdentityBackwardCompatible(t *testing.T) {
	raw, err := json.Marshal(ReadyFrame(BroadcasterIdentity{UserID: "443367221", UserLogin: "streamer"}, []string{SubTypeCheer}, true))
	if err != nil {
		t.Fatal(err)
	}

	// The shape older clients parse: type, event, enabled_subscription_types.
	var legacy struct {
		Type                     string    `json:"type"`
		Event                    *Event    `json:"event"`
		EnabledSubscriptionTypes *[]string `json:"enabled_subscription_types"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("legacy decode: %v", err)
	}
	if legacy.Type != MsgReady || legacy.Event != nil || legacy.EnabledSubscriptionTypes == nil ||
		len(*legacy.EnabledSubscriptionTypes) != 1 || (*legacy.EnabledSubscriptionTypes)[0] != SubTypeCheer {
		t.Fatalf("legacy view = %+v", legacy)
	}

	// Every pre-existing key keeps its name and JSON type; the only new keys
	// are the two identity strings.
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if _, ok := generic["type"].(string); !ok {
		t.Errorf("type = %T, want string", generic["type"])
	}
	if _, ok := generic["enabled_subscription_types"].([]any); !ok {
		t.Errorf("enabled_subscription_types = %T, want array", generic["enabled_subscription_types"])
	}
	for _, k := range []string{"broadcaster_user_id", "broadcaster_user_login"} {
		if _, ok := generic[k].(string); !ok {
			t.Errorf("%s = %T, want string", k, generic[k])
		}
	}
	if len(generic) != 4 {
		t.Errorf("ready keys = %v, want exactly type, broadcaster_user_id, broadcaster_user_login, enabled_subscription_types", generic)
	}

	var current ServerFrame
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	if current.BroadcasterUserID != "443367221" || current.BroadcasterUserLogin != "streamer" {
		t.Fatalf("round trip = %+v", current)
	}
}

// The user row's Twitch columns are normalised: trimmed, login lowercased
// (it is the channel name), NULL as "".
func TestBroadcasterIdentityOf(t *testing.T) {
	str := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		id, login *string
		want      BroadcasterIdentity
	}{
		"both":          {str("443367221"), str("streamer"), BroadcasterIdentity{UserID: "443367221", UserLogin: "streamer"}},
		"mixed case":    {str("443367221"), str("StreamerName"), BroadcasterIdentity{UserID: "443367221", UserLogin: "streamername"}},
		"padded":        {str(" 443367221 "), str(" streamer\n"), BroadcasterIdentity{UserID: "443367221", UserLogin: "streamer"}},
		"null login":    {str("443367221"), nil, BroadcasterIdentity{UserID: "443367221"}},
		"null id":       {nil, str("streamer"), BroadcasterIdentity{UserLogin: "streamer"}},
		"both null":     {nil, nil, BroadcasterIdentity{}},
		"blank columns": {str("  "), str(""), BroadcasterIdentity{}},
	} {
		if got := broadcasterIdentityOf(tc.id, tc.login); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}
