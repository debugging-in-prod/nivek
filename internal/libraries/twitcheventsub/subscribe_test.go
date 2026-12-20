package twitcheventsub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// captureTransport records the create-subscription request bodies and answers
// 202 Accepted, so the Subscribe* payloads can be checked without Twitch.
type captureTransport struct {
	bodies []string
}

func (c *captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	c.bodies = append(c.bodies, string(b))
	return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(`{}`)), Header: http.Header{}}, nil
}

func newCaptureClient() (*clientImpl, *captureTransport) {
	tr := &captureTransport{}
	return &clientImpl{
		cfg:         Config{ClientID: "cid", EventSubSecret: "s", CallbackURL: "https://example.test/cb"},
		httpClient:  &http.Client{Transport: tr},
		token:       "apptok",
		tokenExpiry: time.Now().Add(time.Hour),
	}, tr
}

func TestOverlayAudienceSubscriptionPayloads(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		call      func(*clientImpl) (SubscribeResult, error)
		typ       string
		version   string
		condition map[string]string
	}{
		{"follow v2 with broadcaster as moderator", func(c *clientImpl) (SubscribeResult, error) { return c.SubscribeChannelFollow(ctx, "1337") },
			"channel.follow", "2", map[string]string{"broadcaster_user_id": "1337", "moderator_user_id": "1337"}},
		{"subscribe", func(c *clientImpl) (SubscribeResult, error) { return c.SubscribeChannelSubscribe(ctx, "1337") },
			"channel.subscribe", "1", map[string]string{"broadcaster_user_id": "1337"}},
		{"gift", func(c *clientImpl) (SubscribeResult, error) { return c.SubscribeChannelSubscriptionGift(ctx, "1337") },
			"channel.subscription.gift", "1", map[string]string{"broadcaster_user_id": "1337"}},
		{"resub message", func(c *clientImpl) (SubscribeResult, error) {
			return c.SubscribeChannelSubscriptionMessage(ctx, "1337")
		},
			"channel.subscription.message", "1", map[string]string{"broadcaster_user_id": "1337"}},
		// The raid condition must carry to_broadcaster_user_id ONLY: Twitch
		// rejects a raid condition with any other key set.
		{"incoming raid", func(c *clientImpl) (SubscribeResult, error) { return c.SubscribeChannelRaidIncoming(ctx, "1337") },
			"channel.raid", "1", map[string]string{"to_broadcaster_user_id": "1337"}},
		// Existing types keep their exact condition.
		{"cheer unchanged", func(c *clientImpl) (SubscribeResult, error) { return c.SubscribeChannelCheer(ctx, "1337") },
			"channel.cheer", "1", map[string]string{"broadcaster_user_id": "1337"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, tr := newCaptureClient()
			res, err := tc.call(c)
			if err != nil || !res.OK() {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if len(tr.bodies) != 1 {
				t.Fatalf("requests = %d", len(tr.bodies))
			}
			var got struct {
				Type      string            `json:"type"`
				Version   string            `json:"version"`
				Condition map[string]string `json:"condition"`
				Transport map[string]string `json:"transport"`
			}
			if err := json.Unmarshal([]byte(tr.bodies[0]), &got); err != nil {
				t.Fatalf("decode body %s: %v", tr.bodies[0], err)
			}
			if got.Type != tc.typ || got.Version != tc.version {
				t.Fatalf("type/version = %s/%s, want %s/%s", got.Type, got.Version, tc.typ, tc.version)
			}
			if len(got.Condition) != len(tc.condition) {
				t.Fatalf("condition = %v, want %v", got.Condition, tc.condition)
			}
			for k, v := range tc.condition {
				if got.Condition[k] != v {
					t.Fatalf("condition = %v, want %v", got.Condition, tc.condition)
				}
			}
			if got.Transport["callback"] != "https://example.test/cb" || got.Transport["method"] != "webhook" {
				t.Fatalf("transport = %v", got.Transport)
			}
		})
	}
}

func TestOverlayAudienceSubscriptionsRequireBroadcaster(t *testing.T) {
	ctx := context.Background()
	c, tr := newCaptureClient()
	calls := []func(context.Context, string) (SubscribeResult, error){
		c.SubscribeChannelFollow,
		c.SubscribeChannelSubscribe,
		c.SubscribeChannelSubscriptionGift,
		c.SubscribeChannelSubscriptionMessage,
		c.SubscribeChannelRaidIncoming,
	}
	for i, call := range calls {
		if _, err := call(ctx, ""); err == nil {
			t.Fatalf("call %d accepted an empty broadcaster id", i)
		}
	}
	if len(tr.bodies) != 0 {
		t.Fatalf("sent %d requests for empty ids", len(tr.bodies))
	}
}

func TestOwnerUserID(t *testing.T) {
	var s EventSubSubscription
	s.Condition.BroadcasterUserID = "1"
	if s.OwnerUserID() != "1" {
		t.Fatal("broadcaster_user_id should be the owner")
	}
	var raid EventSubSubscription
	if err := json.Unmarshal([]byte(`{"type":"channel.raid","condition":{"to_broadcaster_user_id":"2","from_broadcaster_user_id":""}}`), &raid); err != nil {
		t.Fatal(err)
	}
	if raid.OwnerUserID() != "2" {
		t.Fatalf("incoming raid owner = %q", raid.OwnerUserID())
	}
	var outgoing EventSubSubscription
	if err := json.Unmarshal([]byte(`{"type":"channel.raid","condition":{"from_broadcaster_user_id":"3","to_broadcaster_user_id":""}}`), &outgoing); err != nil {
		t.Fatal(err)
	}
	if outgoing.OwnerUserID() != "" {
		t.Fatalf("outgoing raid owner = %q, want empty", outgoing.OwnerUserID())
	}
}
