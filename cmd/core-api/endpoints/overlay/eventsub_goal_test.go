package overlay

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

const powerUpBody = `{
	"subscription": {"type":"channel.custom_power_up_redemption.add","condition":{"broadcaster_user_id":"443367221"}},
	"event": {"user_id":"99","user_login":"viewer","user_name":"Viewer",
	          "custom_power_up":{"id":"pu-1","title":"Confetti","bits":500}}
}`

func goalFollowUps() []overlayrelay.Event {
	return []overlayrelay.Event{
		{UserId: 7, Seq: 2, TwitchMessageId: "goal:9:1000", Kind: overlayrelay.KindGoal},
		{UserId: 7, Seq: 3, TwitchMessageId: "goal_unlocked:9", Kind: overlayrelay.KindGoalUnlocked},
	}
}

func pushedKinds(p *fakePusher) []overlayrelay.Kind {
	var kinds []overlayrelay.Kind
	for _, f := range p.frames {
		if f.Event != nil {
			kinds = append(kinds, f.Event.Kind)
		}
	}
	return kinds
}

func equalKinds(a, b []overlayrelay.Kind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestEventSubBitsKindsCountTowardGoal(t *testing.T) {
	for _, tc := range []struct {
		subType, body string
		kind          overlayrelay.Kind
	}{
		{overlayrelay.SubTypeCheer, cheerBody, overlayrelay.KindCheer},
		{overlayrelay.SubTypePowerUp, powerUpBody, overlayrelay.KindPowerUp},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			relay := &fakeIngester{isNew: true, hasDevice: true, followUps: goalFollowUps()}
			pusher := &fakePusher{}
			code := serveEventSub(t, relay, pusher, &fakeCreditor{}, signedRequest("msg-1", tc.subType, tc.body))
			if code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			if len(relay.withEffect) != 1 || !relay.withEffect[0] || relay.deviceCalls != 1 {
				t.Fatalf("want one ingest with the goal effect: withEffect=%v deviceCalls=%d", relay.withEffect, relay.deviceCalls)
			}
			// The Bits event first, then goal, then goal_unlocked: seq order.
			want := []overlayrelay.Kind{tc.kind, overlayrelay.KindGoal, overlayrelay.KindGoalUnlocked}
			if got := pushedKinds(pusher); !equalKinds(got, want) {
				t.Fatalf("pushed %v, want %v", got, want)
			}
		})
	}
}

func TestEventSubRedemptionHasNoGoalEffect(t *testing.T) {
	relay := &fakeIngester{isNew: true, hasDevice: true}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, &fakeCreditor{}, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
	// One device lookup: the overlay-feed gate for redemptions, not a goal check.
	if code != http.StatusNoContent || len(relay.withEffect) != 1 || relay.withEffect[0] || relay.deviceCalls != 1 {
		t.Fatalf("status=%d withEffect=%v deviceCalls=%d", code, relay.withEffect, relay.deviceCalls)
	}
}

func TestEventSubBitsReplayPushesNothing(t *testing.T) {
	relay := &fakeIngester{isNew: false, hasDevice: true, followUps: goalFollowUps()}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, &fakeCreditor{}, signedRequest("msg-1", overlayrelay.SubTypeCheer, cheerBody))
	if code != http.StatusNoContent || pusher.pushes != 0 {
		t.Fatalf("status=%d pushes=%d, want 204 and nothing pushed", code, pusher.pushes)
	}
}

func TestEventSubGoalFailureKeepsCheer(t *testing.T) {
	// IngestWith reports a contained goal failure: the cheer is still stored,
	// acknowledged and pushed; no goal frames.
	relay := &fakeIngester{isNew: true, hasDevice: true, effectErr: errors.New("relation \"nivek.bits_goal\" does not exist")}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, &fakeCreditor{}, signedRequest("msg-1", overlayrelay.SubTypeCheer, cheerBody))
	if code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", code)
	}
	if got := pushedKinds(pusher); !equalKinds(got, []overlayrelay.Kind{overlayrelay.KindCheer}) {
		t.Fatalf("pushed %v, want just the cheer", got)
	}
}

func TestEventSubIngestFailureStillRetries(t *testing.T) {
	// A failure of the event's own transaction is still a 500 (Twitch retries).
	relay := &fakeIngester{err: errors.New("db down"), hasDevice: true}
	code := serveEventSub(t, relay, &fakePusher{}, &fakeCreditor{}, signedRequest("msg-1", overlayrelay.SubTypeCheer, cheerBody))
	if code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", code)
	}
}

func TestGoalEffectForDeviceGate(t *testing.T) {
	cheer := overlayrelay.Incoming{BroadcasterUserID: "1", Kind: overlayrelay.KindCheer}
	if goalEffectFor(quietLogger(), "t", &fakeIngester{}, overlayrelay.Incoming{Kind: overlayrelay.KindSlots}) != nil {
		t.Fatal("non-Bits kind must have no effect")
	}
	// No device and a failed lookup both still count (an effect is returned);
	// the emit flag is covered by overlayrelay's GoalEffect tests.
	for _, relay := range []*fakeIngester{{hasDevice: false}, {deviceErr: errors.New("db down")}} {
		if goalEffectFor(quietLogger(), "t", relay, cheer) == nil || relay.deviceCalls != 1 {
			t.Fatalf("relay %+v: want an effect after one device check", relay)
		}
	}
}

func TestExtensionIngestCountsTowardGoal(t *testing.T) {
	// The extension endpoint shares ingestAndPush; its Bits purchases get the
	// goal effect and push the follow-ups in order.
	relay := &fakeIngester{isNew: true, hasDevice: true, followUps: goalFollowUps()}
	pusher := &fakePusher{}
	in := overlayrelay.Incoming{TwitchMessageID: "tx-1", BroadcasterUserID: "1", Kind: overlayrelay.KindExtension,
		Payload: []byte(`{"user_id":"44","bits":25,"product_sku":"sku"}`)}
	status, done := ingestAndPush(quietLogger(), "overlay extension", relay, pusher, overlayrelay.NewKeyedMutex(), in)
	if status != http.StatusNoContent || done {
		t.Fatalf("status=%d done=%v", status, done)
	}
	want := []overlayrelay.Kind{overlayrelay.KindExtension, overlayrelay.KindGoal, overlayrelay.KindGoalUnlocked}
	if got := pushedKinds(pusher); !equalKinds(got, want) || !relay.withEffect[0] {
		t.Fatalf("pushed %v (withEffect=%v), want %v", got, relay.withEffect, want)
	}

	// Unknown broadcaster is acknowledged, as before.
	relay = &fakeIngester{err: overlayrelay.ErrUnknownBroadcaster}
	if status, done := ingestAndPush(quietLogger(), "overlay extension", relay, &fakePusher{}, overlayrelay.NewKeyedMutex(), in); status != http.StatusNoContent || !done {
		t.Fatalf("unknown broadcaster: status=%d done=%v", status, done)
	}
}
