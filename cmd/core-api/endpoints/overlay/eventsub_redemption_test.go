package overlay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchsig"
)

const testEventSubSecret = "test-overlay-secret-not-real"

type fakeIngester struct {
	mu      sync.Mutex
	isNew   bool
	err     error
	ingests []overlayrelay.Incoming

	// IngestWith: what a new event's effect produced, and which ingests came
	// with an effect.
	followUps   []overlayrelay.Event
	effectErr   error
	withEffect  []bool
	hasDevice   bool
	deviceErr   error
	deviceCalls int
}

func (f *fakeIngester) Ingest(in overlayrelay.Incoming) (overlayrelay.Event, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingests = append(f.ingests, in)
	f.withEffect = append(f.withEffect, false)
	if f.err != nil {
		return overlayrelay.Event{}, false, f.err
	}
	return overlayrelay.Event{UserId: 7, Seq: int64(len(f.ingests)), TwitchMessageId: in.TwitchMessageID, Kind: in.Kind, Payload: in.Payload}, f.isNew, nil
}

func (f *fakeIngester) IngestWith(in overlayrelay.Incoming, effect overlayrelay.Effect) (overlayrelay.IngestResult, error) {
	event, isNew, err := f.Ingest(in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withEffect[len(f.withEffect)-1] = effect != nil
	if err != nil {
		return overlayrelay.IngestResult{}, err
	}
	res := overlayrelay.IngestResult{Event: event, IsNew: isNew}
	if isNew {
		res.FollowUps, res.EffectErr = f.followUps, f.effectErr
	}
	return res, nil
}

func (f *fakeIngester) HasActiveDevice(string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deviceCalls++
	return f.hasDevice, f.deviceErr
}

type fakePusher struct {
	mu     sync.Mutex
	pushes int
	frames []overlayrelay.ServerFrame
}

func (f *fakePusher) Push(_ int, frame overlayrelay.ServerFrame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushes++
	f.frames = append(f.frames, frame)
}

type fakeCreditor struct {
	mu     sync.Mutex
	calls  []slots.RedemptionCredit
	result slots.RedemptionCreditResult
	err    error
	panics bool
}

func (f *fakeCreditor) CreditRedemption(_ context.Context, r slots.RedemptionCredit) (slots.RedemptionCreditResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r)
	if f.panics {
		panic("boom")
	}
	return f.result, f.err
}

func redemptionBody(redemptionID string, cost int) string {
	return fmt.Sprintf(`{
		"subscription": {"type":"channel.channel_points_custom_reward_redemption.add",
		                 "condition":{"broadcaster_user_id":"443367221"}},
		"event": {"id":%q,"user_id":"99","user_login":"viewer","user_name":"Viewer",
		          "user_input":"","status":"unfulfilled",
		          "reward":{"id":"reward-coins","title":"Buy coins","cost":%d}}
	}`, redemptionID, cost)
}

const cheerBody = `{
	"subscription": {"type":"channel.cheer","condition":{"broadcaster_user_id":"443367221"}},
	"event": {"user_id":"99","user_login":"viewer","user_name":"Viewer","is_anonymous":false,"bits":100,"message":"hi"}
}`

// signedRequest builds a notification signed the way Twitch signs it.
func signedRequest(messageID, subType, body string) *http.Request {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	mac := hmac.New(sha256.New, []byte(testEventSubSecret))
	mac.Write([]byte(messageID))
	mac.Write([]byte(ts))
	mac.Write([]byte(body))

	req := httptest.NewRequest(http.MethodPost, "/api/overlay/eventsub", strings.NewReader(body))
	req.Header.Set(twitchsig.HeaderMessageID, messageID)
	req.Header.Set(twitchsig.HeaderMessageTimestamp, ts)
	req.Header.Set(twitchsig.HeaderMessageSignature, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set(overlayrelay.HeaderMessageType, "notification")
	req.Header.Set(overlayrelay.HeaderSubscriptionType, subType)
	return req
}

func serveEventSub(t *testing.T, relay *fakeIngester, pusher *fakePusher, credits redemptionCreditor, req *http.Request) int {
	t.Helper()
	h := eventSubHandler(func() (string, bool) { return testEventSubSecret, true }, quietLogger(), relay, pusher, overlayrelay.NewKeyedMutex(), credits, nil)
	rec := httptest.NewRecorder()
	if err := h(echo.New().NewContext(req, rec)); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return rec.Code
}

func TestEventSubRedemptionCredits(t *testing.T) {
	relay := &fakeIngester{isNew: true, hasDevice: true}
	pusher := &fakePusher{}
	credits := &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionCredited, Coins: 2, Remainder: 50, PointsPerCoin: 100}}

	code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 250)))
	if code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	if len(relay.ingests) != 1 || pusher.pushes != 1 {
		t.Fatalf("overlay forwarding changed: ingests=%d pushes=%d", len(relay.ingests), pusher.pushes)
	}
	want := slots.RedemptionCredit{
		ChannelTwitchID: "443367221",
		ChatterTwitchID: "99",
		ChatterLogin:    "viewer",
		RedemptionID:    "red-1",
		RewardID:        "reward-coins",
		RewardCost:      250,
		Status:          "unfulfilled",
	}
	if len(credits.calls) != 1 || credits.calls[0] != want {
		t.Fatalf("credit calls = %+v", credits.calls)
	}
}

func TestEventSubRedemptionRetryStillCredits(t *testing.T) {
	// A Twitch retry of a message already in the log: not pushed again, but
	// the credit is still attempted (it is idempotent on the redemption id).
	relay := &fakeIngester{isNew: false, hasDevice: true}
	pusher := &fakePusher{}
	credits := &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionCredited, Coins: 1}}

	code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
	if code != http.StatusNoContent || pusher.pushes != 0 || len(credits.calls) != 1 {
		t.Fatalf("status=%d pushes=%d credits=%d", code, pusher.pushes, len(credits.calls))
	}
}

func TestEventSubRedemptionCreditOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		credits  *fakeCreditor
		wantCode int
	}{
		{"transient error retries", &fakeCreditor{err: errors.New("db down")}, http.StatusInternalServerError},
		{"schema not migrated acks", &fakeCreditor{err: fmt.Errorf("load: %w", slots.ErrSchemaNotMigrated)}, http.StatusNoContent},
		{"panic acks", &fakeCreditor{panics: true}, http.StatusNoContent},
		{"not configured", &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionNotConfigured}}, http.StatusNoContent},
		{"other reward", &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionOtherReward}}, http.StatusNoContent},
		{"ignored", &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionIgnored}}, http.StatusNoContent},
		{"below rate", &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionBelowRate, PointsPerCoin: 100}}, http.StatusNoContent},
		{"already credited", &fakeCreditor{result: slots.RedemptionCreditResult{Status: slots.StatusRedemptionAlreadyCredited}}, http.StatusNoContent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			relay := &fakeIngester{isNew: true, hasDevice: true}
			pusher := &fakePusher{}
			code := serveEventSub(t, relay, pusher, c.credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
			if code != c.wantCode {
				t.Fatalf("status = %d, want %d", code, c.wantCode)
			}
			// The overlay got the event no matter what the credit did.
			if len(relay.ingests) != 1 || pusher.pushes != 1 {
				t.Fatalf("overlay forwarding affected: ingests=%d pushes=%d", len(relay.ingests), pusher.pushes)
			}
		})
	}
}

func TestEventSubNilCreditorAcks(t *testing.T) {
	relay := &fakeIngester{isNew: true, hasDevice: true}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, nil, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
	if code != http.StatusNoContent || pusher.pushes != 1 {
		t.Fatalf("status=%d pushes=%d", code, pusher.pushes)
	}
}

func TestEventSubNonRedemptionNotCredited(t *testing.T) {
	relay := &fakeIngester{isNew: true}
	pusher := &fakePusher{}
	credits := &fakeCreditor{}
	code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-c", overlayrelay.SubTypeCheer, cheerBody))
	if code != http.StatusNoContent || pusher.pushes != 1 || len(credits.calls) != 0 {
		t.Fatalf("status=%d pushes=%d credits=%d", code, pusher.pushes, len(credits.calls))
	}
}

func TestEventSubIngestFailureSkipsCredit(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
	}{
		{"transient", errors.New("db down"), http.StatusInternalServerError},
		{"unknown broadcaster", overlayrelay.ErrUnknownBroadcaster, http.StatusNoContent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			relay := &fakeIngester{err: c.err, hasDevice: true}
			pusher := &fakePusher{}
			credits := &fakeCreditor{}
			code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
			if code != c.wantCode || pusher.pushes != 0 || len(credits.calls) != 0 {
				t.Fatalf("status=%d pushes=%d credits=%d", code, pusher.pushes, len(credits.calls))
			}
		})
	}
}

func TestEventSubBadSignatureRejected(t *testing.T) {
	relay := &fakeIngester{isNew: true}
	credits := &fakeCreditor{}
	req := signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100))
	req.Header.Set(twitchsig.HeaderMessageSignature, "sha256=00")
	code := serveEventSub(t, relay, &fakePusher{}, credits, req)
	if code != http.StatusForbidden || len(relay.ingests) != 0 || len(credits.calls) != 0 {
		t.Fatalf("status=%d ingests=%d credits=%d", code, len(relay.ingests), len(credits.calls))
	}
}
