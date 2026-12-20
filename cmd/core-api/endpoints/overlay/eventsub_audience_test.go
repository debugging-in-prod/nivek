package overlay

import (
	"net/http"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// Follow, sub and raid notifications are stored and pushed once like any other
// relay kind, with no Bits goal effect and no channel points credit.
func TestEventSubAudienceKindsIngestAndPush(t *testing.T) {
	for _, tc := range []struct {
		subType, body string
		kind          overlayrelay.Kind
		broadcaster   string
	}{
		{overlayrelay.SubTypeFollow, `{"subscription":{"type":"channel.follow","condition":{"broadcaster_user_id":"443367221","moderator_user_id":"443367221"}},
			"event":{"user_id":"1","user_login":"a","user_name":"A","followed_at":"2026-12-19T10:00:00Z"}}`, overlayrelay.KindFollow, "443367221"},
		{overlayrelay.SubTypeSubscribe, `{"subscription":{"type":"channel.subscribe","condition":{"broadcaster_user_id":"443367221"}},
			"event":{"user_id":"1","user_login":"a","user_name":"A","tier":"1000","is_gift":false}}`, overlayrelay.KindSubscribe, "443367221"},
		{overlayrelay.SubTypeSubGift, `{"subscription":{"type":"channel.subscription.gift","condition":{"broadcaster_user_id":"443367221"}},
			"event":{"user_id":null,"user_login":null,"user_name":null,"total":3,"tier":"1000","cumulative_total":null,"is_anonymous":true}}`, overlayrelay.KindSubGift, "443367221"},
		{overlayrelay.SubTypeResub, `{"subscription":{"type":"channel.subscription.message","condition":{"broadcaster_user_id":"443367221"}},
			"event":{"user_id":"1","user_login":"a","user_name":"A","tier":"1000","message":{"text":"hi"},"cumulative_months":4,"duration_months":1}}`, overlayrelay.KindResub, "443367221"},
		{overlayrelay.SubTypeRaid, `{"subscription":{"type":"channel.raid","condition":{"to_broadcaster_user_id":"443367221"}},
			"event":{"from_broadcaster_user_id":"9","from_broadcaster_user_login":"r","from_broadcaster_user_name":"R","to_broadcaster_user_id":"443367221","viewers":12}}`, overlayrelay.KindRaid, "443367221"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			relay := &fakeIngester{isNew: true, hasDevice: true, followUps: goalFollowUps()}
			pusher := &fakePusher{}
			credits := &fakeCreditor{}
			code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-1", tc.subType, tc.body))
			if code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			if len(relay.ingests) != 1 || relay.ingests[0].Kind != tc.kind || relay.ingests[0].BroadcasterUserID != tc.broadcaster {
				t.Fatalf("ingests = %+v", relay.ingests)
			}
			if relay.withEffect[0] || relay.deviceCalls != 0 {
				t.Fatalf("no goal effect or device lookup expected: withEffect=%v deviceCalls=%d", relay.withEffect, relay.deviceCalls)
			}
			if got := pushedKinds(pusher); !equalKinds(got, []overlayrelay.Kind{tc.kind}) {
				t.Fatalf("pushed %v, want just %s", got, tc.kind)
			}
			if len(credits.calls) != 0 {
				t.Fatalf("credited %v", credits.calls)
			}
		})
	}
}

// An outgoing raid (condition from_broadcaster_user_id) is acknowledged so
// Twitch does not retry it, and nothing is stored or pushed.
func TestEventSubOutgoingRaidIgnored(t *testing.T) {
	body := `{"subscription":{"type":"channel.raid","condition":{"from_broadcaster_user_id":"443367221","to_broadcaster_user_id":""}},
		"event":{"from_broadcaster_user_id":"443367221","to_broadcaster_user_id":"9","viewers":12}}`
	relay := &fakeIngester{isNew: true, hasDevice: true}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, &fakeCreditor{}, signedRequest("msg-1", overlayrelay.SubTypeRaid, body))
	if code != http.StatusNoContent || len(relay.ingests) != 0 || pusher.pushes != 0 {
		t.Fatalf("status=%d ingests=%d pushes=%d, want 204 and nothing stored", code, len(relay.ingests), pusher.pushes)
	}
}
