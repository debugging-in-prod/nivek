package overlay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

// sortedTypes returns types sorted, as EnabledSubscriptions.Enabled does.
func sortedTypes(types ...string) []string {
	out := append([]string(nil), types...)
	sort.Strings(out)
	return out
}

// Already-enabled subscriptions count. A create Twitch accepted (202) does
// not count yet (verification pending), and every failure (403, 5xx,
// transport error) and every 409 against a subscription Twitch lists as not
// enabled is left out.
func TestReconcileRecordsEnabledTypes(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		existing: []twitcheventsub.EventSubSubscription{
			sub("e1", overlayrelay.SubTypeCheer, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("e2", overlayrelay.SubTypeRaid, "111", overlayCB, twitcheventsub.StatusEnabled),
			// Present but failed verification: Twitch answers the create with
			// 409, so it must not be claimed.
			sub("e3", overlayrelay.SubTypeSubGift, "111", overlayCB, "webhook_callback_verification_failed"),
			// Enabled, but on the bot's callback: not ours.
			sub("e4", overlayrelay.SubTypeFollow, "111", "https://peanutbudderbot.com/eventsub", twitcheventsub.StatusEnabled),
		},
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		typeResults: map[string]twitcheventsub.SubscribeResult{
			overlayrelay.SubTypeFollow:    {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubscribe: {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubGift:   {StatusCode: http.StatusConflict},
			overlayrelay.SubTypePowerUp:   {StatusCode: http.StatusInternalServerError, Body: []byte("boom")},
		},
		typeErrs: map[string]error{overlayrelay.SubTypeResub: errors.New("dial tcp: timeout")},
	}
	enabled := overlayrelay.NewEnabledSubscriptions()
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), overlayrelay.NewKeyedMutex(), enabled)

	want := sortedTypes(overlayrelay.SubTypeCheer, overlayrelay.SubTypeRaid)
	if got := enabled.Enabled("111"); !reflect.DeepEqual(got, want) {
		t.Fatalf("enabled = %v, want %v", got, want)
	}
	// The redemption create was accepted, but is not claimed before its
	// webhook verification.
	if !contains(f.created, overlayrelay.SubTypeRedemption+"|111") {
		t.Fatalf("redemption was not created: %v", f.created)
	}
	// Existing enabled ones were not created again.
	for _, c := range f.created {
		if c == overlayrelay.SubTypeCheer+"|111" || c == overlayrelay.SubTypeRaid+"|111" {
			t.Fatalf("re-created an enabled subscription: %v", f.created)
		}
	}
	// A broadcaster reconcile never saw reports nothing.
	if got := enabled.Enabled("999"); got != nil {
		t.Fatalf("unknown broadcaster = %v, want nil", got)
	}
}

// A failed Twitch list records nothing, so a connecting overlay is told
// nothing is confirmed.
func TestReconcileListFailureRecordsNothing(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{listErr: errors.New("helix 503"), subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	enabled := overlayrelay.NewEnabledSubscriptions()
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, enabled)
	if got := enabled.Enabled("111"); got != nil {
		t.Fatalf("enabled after list failure = %v, want nil", got)
	}
	if len(f.created) != 0 {
		t.Fatalf("created after list failure: %v", f.created)
	}
}

// Pruning a subscription nobody needs clears it.
func TestReconcilePruneClearsType(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		existing: []twitcheventsub.EventSubSubscription{
			sub("p1", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
		},
	}
	enabled := overlayrelay.NewEnabledSubscriptions()
	enabled.Set("222", overlayrelay.SubTypeCheer, true)
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, nil, quietLogger(), overlayrelay.NewKeyedMutex(), enabled)
	if len(f.deleted) != 1 {
		t.Fatalf("deleted = %v", f.deleted)
	}
	if got := enabled.Enabled("222"); got != nil {
		t.Fatalf("enabled after prune = %v, want nil", got)
	}
}

// listHookClient runs onList right after the list is read, to simulate a
// write landing while the reconcile's list is in flight.
type listHookClient struct {
	*fakeEventSubClient
	onList func()
}

func (c *listHookClient) ListEventSubSubscriptions(ctx context.Context) ([]twitcheventsub.EventSubSubscription, error) {
	subs, err := c.fakeEventSubClient.ListEventSubSubscriptions(ctx)
	c.onList()
	return subs, err
}

// A write recorded after the reconcile read its versions (here a revocation
// clearing raid) wins over the reconcile's stale list, and the other types
// that list showed enabled are still recorded rather than left unlisted until
// a later notification, restart or mint.
func TestReconcileStaleListDoesNotOverwrite(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	f := &listHookClient{
		fakeEventSubClient: &fakeEventSubClient{
			existing:  enabledAllTypes("111"),
			subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		},
		onList: func() { enabled.Set("111", overlayrelay.SubTypeRaid, false) },
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), overlayrelay.NewKeyedMutex(), enabled)
	for _, typ := range enabled.Enabled("111") {
		if typ == overlayrelay.SubTypeRaid {
			t.Fatalf("stale list re-claimed raid: %v", enabled.Enabled("111"))
		}
	}
	var want []string
	for _, typ := range overlaySubTypes {
		if typ != overlayrelay.SubTypeRaid {
			want = append(want, typ)
		}
	}
	if got := enabled.Enabled("111"); !reflect.DeepEqual(got, sortedTypes(want...)) {
		t.Fatalf("enabled = %v, want every listed type but raid %v", got, sortedTypes(want...))
	}
}

// The mint path seeds from Twitch's list and does not re-create enabled
// types. Creates Twitch accepted are not recorded until verified.
func TestSubscribeOverlayWebhooksRecordsEnabledTypes(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		existing: []twitcheventsub.EventSubSubscription{
			sub("e1", overlayrelay.SubTypeRaid, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("x1", overlayrelay.SubTypeCheer, "999", overlayCB, twitcheventsub.StatusEnabled),
		},
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		typeResults: map[string]twitcheventsub.SubscribeResult{
			overlayrelay.SubTypeFollow:    {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubscribe: {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubGift:   {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeResub:     {StatusCode: http.StatusForbidden},
		},
	}
	enabled := overlayrelay.NewEnabledSubscriptions()
	// A stale claim from before is replaced by Twitch's answer.
	enabled.Set("111", overlayrelay.SubTypeFollow, true)

	subscribeOverlayWebhooks(context.Background(), f, overlayCB, "111", quietLogger(), enabled)

	want := []string{overlayrelay.SubTypeRaid}
	if got := enabled.Enabled("111"); !reflect.DeepEqual(got, want) {
		t.Fatalf("enabled = %v, want %v", got, want)
	}
	for _, c := range f.created {
		if c == overlayrelay.SubTypeRaid+"|111" {
			t.Fatalf("re-created the enabled raid subscription: %v", f.created)
		}
	}
	if got := enabled.Enabled("999"); got != nil {
		t.Fatalf("another broadcaster's list entry was recorded: %v", got)
	}
}

// With the list down the mint path still creates every type, and claims
// neither the accepted (verification-pending) creates nor a 409 it could not
// confirm, so the broadcaster stays unknown.
func TestSubscribeOverlayWebhooksListFailure(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		listErr:   errors.New("helix 503"),
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		typeResults: map[string]twitcheventsub.SubscribeResult{
			overlayrelay.SubTypeFollow: {StatusCode: http.StatusConflict},
		},
	}
	enabled := overlayrelay.NewEnabledSubscriptions()
	subscribeOverlayWebhooks(context.Background(), f, overlayCB, "111", quietLogger(), enabled)
	if got, want := sorted(f.created), sorted(allTypesFor("111")); got != want {
		t.Fatalf("attempted = %s, want %s", got, want)
	}
	if types, known := enabled.Known("111"); known {
		t.Fatalf("unconfirmed creates were recorded: %v", types)
	}
}

// Revoking the last device clears the deleted types; a kept redemption
// subscription stays recorded.
func TestUnsubscribeOverlayWebhooksClearsTypes(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{existing: enabledAllTypes("111")}
	enabled := overlayrelay.NewEnabledSubscriptions()
	for _, typ := range overlaySubTypes {
		enabled.Set("111", typ, true)
	}
	rewards := &fakeRewards{configured: map[string]bool{"111": true}}
	unsubscribeOverlayWebhooks(context.Background(), f, overlayCB, "111", fakeDevices{}, rewards, quietLogger(), enabled)
	if got := enabled.Enabled("111"); !reflect.DeepEqual(got, []string{overlayrelay.SubTypeRedemption}) {
		t.Fatalf("enabled = %v, want only the kept redemption", got)
	}
}

func TestSyncRedemptionSubscriptionRecordsType(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()

	on := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	syncRedemptionSubscription(context.Background(), on, overlayCB, "222", &fakeRewards{configured: map[string]bool{"222": true}}, fakeDevices{}, quietLogger(), enabled)
	if got := enabled.Enabled("222"); got != nil {
		t.Fatalf("after accepted create = %v, want nil until verified", got)
	}
	// Webhook verification completes.
	enabled.Set("222", overlayrelay.SubTypeRedemption, true)

	off := &fakeEventSubClient{existing: []twitcheventsub.EventSubSubscription{
		sub("r1", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
	}}
	syncRedemptionSubscription(context.Background(), off, overlayCB, "222", &fakeRewards{}, fakeDevices{}, quietLogger(), enabled)
	if got := enabled.Enabled("222"); got != nil {
		t.Fatalf("after delete = %v, want nil", got)
	}

	denied := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusForbidden}}
	syncRedemptionSubscription(context.Background(), denied, overlayCB, "333", &fakeRewards{configured: map[string]bool{"333": true}}, fakeDevices{}, quietLogger(), enabled)
	if got := enabled.Enabled("333"); got != nil {
		t.Fatalf("after 403 = %v, want nil", got)
	}
}

// The boot reconcile, device mints and device revokes for several
// broadcasters run concurrently against a goroutine-safe fake of Twitch, with
// readers polling. Whatever the interleaving, the tracked set must end equal
// to what Twitch actually holds enabled (new creates stay
// verification-pending in the fake). Run with -race.
func TestEnabledTypesConcurrentReconcileMintRevoke(t *testing.T) {
	t.Parallel()
	ids := []string{"111", "222", "333"}
	for iter := 0; iter < 25; iter++ {
		f := newStatefulTwitch(enabledAllTypes("111")...)
		locks := NewSubscriptionLocks()
		enabled := overlayrelay.NewEnabledSubscriptions()
		state := &liveState{}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			reconcileSubscriptions(context.Background(), f, overlayCB, ids, nil, quietLogger(), locks, enabled)
		}()
		for _, id := range ids {
			id := id
			wg.Add(3)
			go func() {
				defer wg.Done()
				runSubscriptionJob(quietLogger(), "mint", locks, id, func(ctx context.Context) {
					subscribeOverlayWebhooks(ctx, f, overlayCB, id, quietLogger(), enabled)
				})
			}()
			go func() {
				defer wg.Done()
				if id != "333" {
					return
				}
				runSubscriptionJob(quietLogger(), "revoke", locks, id, func(ctx context.Context) {
					unsubscribeOverlayWebhooks(ctx, f, overlayCB, id, state, state, quietLogger(), enabled)
				})
			}()
			go func() {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					_ = enabled.Enabled(id)
				}
			}()
		}
		wg.Wait()

		for _, id := range ids {
			// A nil set prints as [], like an empty Twitch store.
			if got, want := fmt.Sprint(enabled.Enabled(id)), f.enabledTypes(id); got != want {
				t.Fatalf("iter %d broadcaster %s: tracked %s, Twitch holds %s", iter, id, got, want)
			}
		}
	}
}

// A revocation message clears the revoked type.
func TestEventSubRevocationClearsType(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	enabled.Set("443367221", overlayrelay.SubTypeFollow, true)
	enabled.Set("443367221", overlayrelay.SubTypeRaid, true)

	body := `{"subscription":{"type":"channel.follow","status":"authorization_revoked","condition":{"broadcaster_user_id":"443367221","moderator_user_id":"443367221"}}}`
	req := signedRequest("rev-1", overlayrelay.SubTypeFollow, body)
	req.Header.Set(overlayrelay.HeaderMessageType, overlayrelay.MessageTypeRevocation)

	h := eventSubHandler(func() (string, bool) { return testEventSubSecret, true }, quietLogger(), &fakeIngester{}, &fakePusher{}, overlayrelay.NewKeyedMutex(), nil, enabled)
	rec := httptest.NewRecorder()
	if err := h(echo.New().NewContext(req, rec)); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := enabled.Enabled("443367221"); !reflect.DeepEqual(got, []string{overlayrelay.SubTypeRaid}) {
		t.Fatalf("enabled = %v, want only raid", got)
	}
}

// The ready frame carries the broadcaster's confirmed types, sorted. Once
// the broadcaster is known the field is present even when empty; it is left
// out when the broadcaster was never reconciled or the Twitch id lookup
// fails.
func TestConnectReadyFrameEnabledSubscriptionTypes(t *testing.T) {
	t.Parallel()
	enabled := overlayrelay.NewEnabledSubscriptions()
	enabled.Set("111", overlayrelay.SubTypeRaid, true)
	enabled.Set("111", overlayrelay.SubTypeRedemption, true)

	for name, tc := range map[string]struct {
		relay   *fakeConnectRelay
		enabled *overlayrelay.EnabledSubscriptions
		want    string
	}{
		"confirmed":          {&fakeConnectRelay{twitchID: "111"}, enabled, `{"type":"ready","broadcaster_user_id":"111","enabled_subscription_types":["channel.channel_points_custom_reward_redemption.add","channel.raid"]}`},
		"never reconciled":   {&fakeConnectRelay{twitchID: "999"}, enabled, `{"type":"ready","broadcaster_user_id":"999"}`},
		"no twitch id":       {&fakeConnectRelay{}, enabled, `{"type":"ready"}`},
		"lookup failure":     {&fakeConnectRelay{twitchID: "111", twitchErr: errors.New("db down")}, enabled, `{"type":"ready"}`},
		"tracking not wired": {&fakeConnectRelay{twitchID: "111"}, nil, `{"type":"ready","broadcaster_user_id":"111"}`},
		"cleared after claim": {&fakeConnectRelay{twitchID: "222"}, func() *overlayrelay.EnabledSubscriptions {
			e := overlayrelay.NewEnabledSubscriptions()
			e.Set("222", overlayrelay.SubTypeFollow, true)
			e.Set("222", overlayrelay.SubTypeFollow, false)
			return e
		}(), `{"type":"ready","broadcaster_user_id":"222","enabled_subscription_types":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			conn, ctx := dialConnectEnabled(t, tc.relay, tc.enabled, 0)
			if got := readRaw(t, ctx, conn); got != tc.want {
				t.Fatalf("ready = %s\nwant    %s", got, tc.want)
			}
		})
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
