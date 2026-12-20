package overlay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

// These tests drive the "subscriptions" frame end to end: a real Registry and
// EnabledSubscriptions wired together exactly as routes.RegisterRoutes does
// (enabled.OnChange(registry.PushSubscriptions)), a real connect handler with
// an overlay attached over a websocket, and the change arriving from the
// eventsub webhook or the reconcile. Run with -race.

// wiredOverlay attaches an overlay for user 7 (broadcaster twitchID) and
// returns it after reading its ready frame, which it also returns verbatim.
func wiredOverlay(t *testing.T, twitchID string, enabled *overlayrelay.EnabledSubscriptions) (*websocket.Conn, context.Context, *overlayrelay.Registry, string) {
	t.Helper()
	registry := overlayrelay.NewRegistry()
	enabled.OnChange(registry.PushSubscriptions)
	conn, ctx := dialConnectWith(t, &fakeConnectRelay{twitchID: twitchID}, registry, enabled, 0)
	return conn, ctx, registry, readRaw(t, ctx, conn)
}

// expectNoFrame fails if a frame arrives within wait. coder/websocket closes
// the connection when a read's context expires, so call it last.
func expectNoFrame(t *testing.T, ctx context.Context, conn *websocket.Conn, wait time.Duration) {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if _, raw, err := conn.Read(rctx); err == nil {
		t.Fatalf("unexpected frame: %s", raw)
	}
}

// serveWebhook sends a signed message of messageType through the overlay
// eventsub handler and returns the response.
func serveWebhook(t *testing.T, enabled *overlayrelay.EnabledSubscriptions, pusher eventSubPusher, relay *fakeIngester, messageType, subType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := signedRequest("msg-"+messageType+"-"+subType, subType, body)
	req.Header.Set(overlayrelay.HeaderMessageType, messageType)
	if relay == nil {
		relay = &fakeIngester{}
	}
	h := eventSubHandler(func() (string, bool) { return testEventSubSecret, true }, quietLogger(), relay, pusher, overlayrelay.NewKeyedMutex(), &fakeCreditor{}, enabled)
	rec := httptest.NewRecorder()
	if err := h(echo.New().NewContext(req, rec)); err != nil {
		t.Fatal(err)
	}
	return rec
}

func verificationBody(subType, condition string) string {
	return `{"challenge":"pogchamp-challenge","subscription":{"id":"s1","type":"` + subType + `","status":"webhook_callback_verification_pending","condition":` + condition + `,"transport":{"method":"webhook","callback":"` + overlayCB + `"}}}`
}

const (
	subsFrameCheer = `{"type":"subscriptions","enabled_subscription_types":["channel.cheer"]}`
	subsFrameEmpty = `{"type":"subscriptions","enabled_subscription_types":[]}`
)

// A 202 from CreateSubscription only means verification is pending: the type
// is not claimed until nivek answers Twitch's webhook_callback_verification.
func TestAcceptedCreateNotEnabledUntilVerified(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}

	createOverlaySub(context.Background(), f, overlayrelay.SubTypeCheer, "111", quietLogger(), enabled)
	if types, known := enabled.Known("111"); known {
		t.Fatalf("202 recorded %v before verification", types)
	}

	// A 202 also never clears a type the verification already recorded (the
	// challenge can be answered before the create's response is read).
	enabled.Set("222", overlayrelay.SubTypeCheer, true)
	createOverlaySub(context.Background(), f, overlayrelay.SubTypeCheer, "222", quietLogger(), enabled)
	if got := enabled.Enabled("222"); !reflect.DeepEqual(got, []string{overlayrelay.SubTypeCheer}) {
		t.Fatalf("202 cleared a verified type: %v", got)
	}

	rec := serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeVerification, overlayrelay.SubTypeCheer,
		verificationBody(overlayrelay.SubTypeCheer, `{"broadcaster_user_id":"111"}`))
	if rec.Code != http.StatusOK || rec.Body.String() != "pogchamp-challenge" {
		t.Fatalf("verification response = %d %q", rec.Code, rec.Body.String())
	}
	if got := enabled.Enabled("111"); !reflect.DeepEqual(got, []string{overlayrelay.SubTypeCheer}) {
		t.Fatalf("after verification = %v", got)
	}
}

// Verifications that are not for an overlay type, name no broadcaster (an
// outgoing raid) or fail the signature record nothing.
func TestVerificationIgnoresForeignOrUnverified(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeVerification, "stream.online",
		verificationBody("stream.online", `{"broadcaster_user_id":"111"}`))
	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeVerification, overlayrelay.SubTypeRaid,
		verificationBody(overlayrelay.SubTypeRaid, `{"from_broadcaster_user_id":"111"}`))
	if types, known := enabled.Known("111"); known {
		t.Fatalf("recorded %v", types)
	}

	req := signedRequest("bad", overlayrelay.SubTypeCheer, verificationBody(overlayrelay.SubTypeCheer, `{"broadcaster_user_id":"333"}`))
	req.Header.Set(overlayrelay.HeaderMessageType, overlayrelay.MessageTypeVerification)
	req.Header.Set("Twitch-Eventsub-Message-Signature", "sha256=00")
	rec := httptest.NewRecorder()
	h := eventSubHandler(func() (string, bool) { return testEventSubSecret, true }, quietLogger(), &fakeIngester{}, &fakePusher{}, overlayrelay.NewKeyedMutex(), nil, enabled)
	if err := h(echo.New().NewContext(req, rec)); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad signature status = %d", rec.Code)
	}
	if types, known := enabled.Known("333"); known {
		t.Fatalf("unsigned verification recorded %v", types)
	}
}

// Webhook verification completing pushes the new set to the connected
// overlay, and a repeated verification (no change) pushes nothing.
func TestVerificationPushesSubscriptionsFrame(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	conn, ctx, _, ready := wiredOverlay(t, "111", enabled)
	if ready != `{"type":"ready","broadcaster_user_id":"111"}` {
		t.Fatalf("ready = %s", ready)
	}

	// The mint's create is accepted: nothing changes, nothing is pushed yet.
	createOverlaySub(context.Background(), &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}},
		overlayrelay.SubTypeCheer, "111", quietLogger(), enabled)

	body := verificationBody(overlayrelay.SubTypeCheer, `{"broadcaster_user_id":"111"}`)
	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeVerification, overlayrelay.SubTypeCheer, body)
	if got := readRaw(t, ctx, conn); got != subsFrameCheer {
		t.Fatalf("frame = %s\nwant    %s", got, subsFrameCheer)
	}

	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeVerification, overlayrelay.SubTypeCheer, body)
	expectNoFrame(t, ctx, conn, 300*time.Millisecond)
}

// A revocation removes the type and pushes the updated set to the connected
// overlay; a repeat revocation (no change) pushes nothing.
func TestRevocationPushesSubscriptionsFrame(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	enabled.Set("443367221", overlayrelay.SubTypeFollow, true)
	enabled.Set("443367221", overlayrelay.SubTypeRaid, true)
	conn, ctx, _, ready := wiredOverlay(t, "443367221", enabled)
	if want := `{"type":"ready","broadcaster_user_id":"443367221","enabled_subscription_types":["channel.follow","channel.raid"]}`; ready != want {
		t.Fatalf("ready = %s", ready)
	}

	body := `{"subscription":{"type":"channel.follow","status":"authorization_revoked","condition":{"broadcaster_user_id":"443367221","moderator_user_id":"443367221"}}}`
	if rec := serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeRevocation, overlayrelay.SubTypeFollow, body); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := readRaw(t, ctx, conn), `{"type":"subscriptions","enabled_subscription_types":["channel.raid"]}`; got != want {
		t.Fatalf("frame = %s\nwant    %s", got, want)
	}

	// Revoking the last type leaves an authoritative empty list.
	raid := `{"subscription":{"type":"channel.raid","status":"authorization_revoked","condition":{"to_broadcaster_user_id":"443367221"}}}`
	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeRevocation, overlayrelay.SubTypeRaid, raid)
	if got := readRaw(t, ctx, conn); got != subsFrameEmpty {
		t.Fatalf("frame = %s\nwant    %s", got, subsFrameEmpty)
	}

	serveWebhook(t, enabled, &fakePusher{}, nil, overlayrelay.MessageTypeRevocation, overlayrelay.SubTypeRaid, raid)
	expectNoFrame(t, ctx, conn, 300*time.Millisecond)
}

// An overlay that connected before the boot reconcile finished gets the
// reconciled set as one frame, with no follow-up frames for the failed or
// verification-pending creates that change nothing.
func TestReconcileAfterConnectPushesSubscriptionsFrame(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	conn, ctx, _, ready := wiredOverlay(t, "111", enabled)
	if ready != `{"type":"ready","broadcaster_user_id":"111"}` {
		t.Fatalf("ready = %s", ready)
	}

	f := &fakeEventSubClient{
		existing: []twitcheventsub.EventSubSubscription{
			sub("e1", overlayrelay.SubTypeRaid, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("e2", overlayrelay.SubTypeCheer, "111", overlayCB, twitcheventsub.StatusEnabled),
		},
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		typeResults: map[string]twitcheventsub.SubscribeResult{
			overlayrelay.SubTypeFollow: {StatusCode: http.StatusForbidden},
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), NewSubscriptionLocks(), enabled)

	if got, want := readRaw(t, ctx, conn), `{"type":"subscriptions","enabled_subscription_types":["channel.cheer","channel.raid"]}`; got != want {
		t.Fatalf("frame = %s\nwant    %s", got, want)
	}
	expectNoFrame(t, ctx, conn, 300*time.Millisecond)
}

// A reconcile that finds nothing enabled still tells the waiting overlay, with
// an empty list: the broadcaster went from unknown to known.
func TestReconcileAfterConnectEmptySetPushesEmptyList(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	conn, ctx, _, _ := wiredOverlay(t, "111", enabled)

	f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), NewSubscriptionLocks(), enabled)

	if got := readRaw(t, ctx, conn); got != subsFrameEmpty {
		t.Fatalf("frame = %s\nwant    %s", got, subsFrameEmpty)
	}
}

// A notification proves its subscription is enabled. The subscriptions frame
// it causes goes out before the event and does not disturb the event's seq.
func TestNotificationMarksEnabledBeforeEvent(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	conn, ctx, registry, _ := wiredOverlay(t, "443367221", enabled)

	relay := &fakeIngester{isNew: true, hasDevice: true}
	if rec := serveWebhook(t, enabled, registry, relay, "notification", overlayrelay.SubTypeCheer, cheerBody); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := readRaw(t, ctx, conn); got != subsFrameCheer {
		t.Fatalf("first frame = %s\nwant          %s", got, subsFrameCheer)
	}
	var event overlayrelay.ServerFrame
	if err := json.Unmarshal([]byte(readRaw(t, ctx, conn)), &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != overlayrelay.MsgEvent || event.Event == nil || event.Event.Seq != 1 || event.Event.Kind != overlayrelay.KindCheer || event.EnabledSubscriptionTypes != nil {
		t.Fatalf("second frame = %+v", event)
	}

	// A second delivery changes nothing, so only the event is pushed.
	serveWebhook(t, enabled, registry, relay, "notification", overlayrelay.SubTypeCheer, cheerBody)
	frames := readFrames(t, ctx, conn, 1, 2*time.Second)
	if got := frameSummary(frames); got != "event:cheer" {
		t.Fatalf("frames = %s", got)
	}
}

// A change during replay is queued, not written mid-backlog: it reaches the
// overlay after ready (which already reflects it), and the replayed event and
// ready are unaffected.
func TestSubscriptionsFrameDuringReplayFollowsReady(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	registry := overlayrelay.NewRegistry()
	enabled.OnChange(registry.PushSubscriptions)
	relay := &fakeConnectRelay{
		twitchID: "111",
		backlog:  []overlayrelay.Event{{Seq: 1, TwitchMessageId: "m1", Kind: overlayrelay.KindCheer, Payload: json.RawMessage(`{}`)}},
		onReplay: func() { enabled.Set("111", overlayrelay.SubTypeCheer, true) },
	}
	conn, ctx := dialConnectWith(t, relay, registry, enabled, 0)

	var first overlayrelay.ServerFrame
	if err := json.Unmarshal([]byte(readRaw(t, ctx, conn)), &first); err != nil {
		t.Fatal(err)
	}
	if first.Type != overlayrelay.MsgEvent || first.Event == nil || first.Event.Seq != 1 {
		t.Fatalf("first frame = %+v", first)
	}
	if got, want := readRaw(t, ctx, conn), `{"type":"ready","broadcaster_user_id":"111","enabled_subscription_types":["channel.cheer"]}`; got != want {
		t.Fatalf("ready = %s\nwant    %s", got, want)
	}
	if got := readRaw(t, ctx, conn); got != subsFrameCheer {
		t.Fatalf("after ready = %s\nwant          %s", got, subsFrameCheer)
	}
}
