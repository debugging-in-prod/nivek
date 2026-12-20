package overlay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

const overlayCB = "https://peanutbudderbot.com/api/overlay/eventsub"

func quietLogger() *logrus.Logger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

// fakeEventSubClient embeds the interface (so unimplemented methods panic if hit)
// and records the create/delete calls the reconcile makes.
type fakeEventSubClient struct {
	twitcheventsub.TwitchEventSubClient
	existing  []twitcheventsub.EventSubSubscription
	created   []string // "type|broadcaster"
	deleted   []string // subscription ids
	subResult twitcheventsub.SubscribeResult
	// typeResults and typeErrs override subResult per subscription type, to
	// simulate one type failing (403, 409, 5xx, transport error).
	typeResults map[string]twitcheventsub.SubscribeResult
	typeErrs    map[string]error
	// listErr makes ListEventSubSubscriptions fail.
	listErr error
}

func (f *fakeEventSubClient) record(subType, id string) (twitcheventsub.SubscribeResult, error) {
	f.created = append(f.created, subType+"|"+id)
	if err := f.typeErrs[subType]; err != nil {
		return twitcheventsub.SubscribeResult{}, err
	}
	if res, ok := f.typeResults[subType]; ok {
		return res, nil
	}
	return f.subResult, nil
}

func (f *fakeEventSubClient) SubscribeChannelFollow(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeFollow, id)
}

func (f *fakeEventSubClient) SubscribeChannelSubscribe(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeSubscribe, id)
}

func (f *fakeEventSubClient) SubscribeChannelSubscriptionGift(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeSubGift, id)
}

func (f *fakeEventSubClient) SubscribeChannelSubscriptionMessage(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeResub, id)
}

func (f *fakeEventSubClient) SubscribeChannelRaidIncoming(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeRaid, id)
}

func (f *fakeEventSubClient) ListEventSubSubscriptions(context.Context) ([]twitcheventsub.EventSubSubscription, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.existing, nil
}

func (f *fakeEventSubClient) DeleteEventSubSubscription(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeEventSubClient) SubscribeChannelCheer(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeCheer, id)
}

func (f *fakeEventSubClient) SubscribeChannelPointsRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypeRedemption, id)
}

func (f *fakeEventSubClient) SubscribeCustomPowerUpRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.record(overlayrelay.SubTypePowerUp, id)
}

// sub builds a subscription as Twitch lists it. An incoming channel.raid
// subscription carries the broadcaster as to_broadcaster_user_id and has no
// broadcaster_user_id, exactly as the relay creates it.
func sub(id, subType, broadcaster, callback, status string) twitcheventsub.EventSubSubscription {
	var s twitcheventsub.EventSubSubscription
	s.ID = id
	s.Type = subType
	s.Status = status
	if subType == overlayrelay.SubTypeRaid {
		s.Condition.ToBroadcasterUserID = broadcaster
	} else {
		s.Condition.BroadcasterUserID = broadcaster
	}
	s.Transport.Method = "webhook"
	s.Transport.Callback = callback
	return s
}

func TestIsOverlaySub(t *testing.T) {
	t.Parallel()
	cheerOnOverlay := sub("1", overlayrelay.SubTypeCheer, "111", overlayCB, twitcheventsub.StatusEnabled)
	if !isOverlaySub(cheerOnOverlay, overlayCB) {
		t.Fatal("overlay cheer on overlay callback should match")
	}
	// Overlay type but bot callback -> not ours (guards against deleting bot subs).
	if isOverlaySub(sub("2", overlayrelay.SubTypeCheer, "111", "https://peanutbudderbot.com/eventsub", twitcheventsub.StatusEnabled), overlayCB) {
		t.Fatal("overlay type on a different callback must not match")
	}
	// Bot type on the overlay callback -> not ours.
	if isOverlaySub(sub("3", "stream.online", "111", overlayCB, twitcheventsub.StatusEnabled), overlayCB) {
		t.Fatal("non-overlay type must not match")
	}
	// Non-webhook transport -> not ours.
	ws := cheerOnOverlay
	ws.Transport.Method = "websocket"
	if isOverlaySub(ws, overlayCB) {
		t.Fatal("non-webhook transport must not match")
	}
}

func TestOverlayConfigured(t *testing.T) {
	t.Parallel()
	both := coreconfig.CoreAPIConfig{OverlayEventSubSecret: "s", OverlayEventSubCallbackURL: overlayCB}
	if !overlayConfigured(both) {
		t.Fatal("both set should be configured")
	}
	for _, c := range []coreconfig.CoreAPIConfig{
		{OverlayEventSubSecret: "s"},
		{OverlayEventSubCallbackURL: overlayCB},
		{},
	} {
		if overlayConfigured(c) {
			t.Fatalf("partial/empty config should not be configured: %+v", c)
		}
	}
}

func TestReconcileCreatesMissing(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)

	if got, want := sorted(f.created), sorted(allTypesFor("111")); got != want {
		t.Fatalf("created = %s, want all overlay types for 111: %s", got, want)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("nothing should be deleted, got %v", f.deleted)
	}
}

// allTypesFor returns "type|id" for every overlay subscription type.
func allTypesFor(id string) []string {
	out := make([]string, 0, len(overlaySubTypes))
	for _, subType := range overlaySubTypes {
		out = append(out, subType+"|"+id)
	}
	return out
}

// enabledAllTypes returns an enabled overlay subscription of every type for
// broadcaster, with ids "<type>-<broadcaster>".
func enabledAllTypes(broadcaster string) []twitcheventsub.EventSubSubscription {
	out := make([]twitcheventsub.EventSubSubscription, 0, len(overlaySubTypes))
	for _, subType := range overlaySubTypes {
		out = append(out, sub(subType+"-"+broadcaster, subType, broadcaster, overlayCB, twitcheventsub.StatusEnabled))
	}
	return out
}

func TestOverlaySubTypesIncludeAudienceEvents(t *testing.T) {
	t.Parallel()
	want := []string{
		"channel.cheer",
		"channel.channel_points_custom_reward_redemption.add",
		"channel.custom_power_up_redemption.add",
		"channel.follow",
		"channel.subscribe",
		"channel.subscription.gift",
		"channel.subscription.message",
		"channel.raid",
	}
	if got := fmt.Sprint(overlaySubTypes); got != fmt.Sprint(want) {
		t.Fatalf("overlaySubTypes = %s, want %s", got, fmt.Sprint(want))
	}
}

// An incoming raid subscription is matched to its broadcaster through
// to_broadcaster_user_id: it counts as ours, as enabled for that broadcaster
// (not recreated) and is never pruned as if it had no broadcaster.
func TestReconcileRaidSubscriptionKeyedOnToBroadcaster(t *testing.T) {
	t.Parallel()
	raid := sub("raid111", overlayrelay.SubTypeRaid, "111", overlayCB, twitcheventsub.StatusEnabled)
	if raid.Condition.BroadcasterUserID != "" || raid.OwnerUserID() != "111" {
		t.Fatalf("raid sub fixture: %+v", raid.Condition)
	}
	if !isOverlaySub(raid, overlayCB) {
		t.Fatal("incoming raid on the overlay callback should match")
	}
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing:  enabledAllTypes("111"),
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)
	if len(f.created) != 0 || len(f.deleted) != 0 {
		t.Fatalf("created = %v deleted = %v, want nothing", f.created, f.deleted)
	}

	// Without a device the raid subscription is pruned like the others.
	f = &fakeEventSubClient{existing: []twitcheventsub.EventSubSubscription{raid}}
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, nil, quietLogger(), nil, nil)
	if got := sorted(f.deleted); got != "[raid111]" {
		t.Fatalf("deleted = %s, want [raid111]", got)
	}
}

// One type failing (403 for a broadcaster who signed in before the follower or
// subscription scopes, 409 already exists, a 5xx or a transport error) is
// logged and never stops the remaining types being created.
func TestSubscribeOverlayWebhooksFailuresAreNotFatal(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		typeResults: map[string]twitcheventsub.SubscribeResult{
			overlayrelay.SubTypeFollow:    {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubscribe: {StatusCode: http.StatusForbidden},
			overlayrelay.SubTypeSubGift:   {StatusCode: http.StatusConflict},
			overlayrelay.SubTypeResub:     {StatusCode: http.StatusInternalServerError, Body: []byte("boom")},
		},
		typeErrs: map[string]error{overlayrelay.SubTypeCheer: errors.New("dial tcp: timeout")},
	}
	subscribeOverlayWebhooks(context.Background(), f, overlayCB, "111", quietLogger(), nil)
	if got, want := sorted(f.created), sorted(allTypesFor("111")); got != want {
		t.Fatalf("attempted = %s, want every type attempted: %s", got, want)
	}
}

func TestOverlaySubScope(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		overlayrelay.SubTypeCheer:      "bits:read",
		overlayrelay.SubTypePowerUp:    "bits:read",
		overlayrelay.SubTypeRedemption: "channel:read:redemptions",
		overlayrelay.SubTypeFollow:     "moderator:read:followers",
		overlayrelay.SubTypeSubscribe:  "channel:read:subscriptions",
		overlayrelay.SubTypeSubGift:    "channel:read:subscriptions",
		overlayrelay.SubTypeResub:      "channel:read:subscriptions",
	}
	for subType, want := range cases {
		if got := overlaySubScope(subType); got != want {
			t.Errorf("%s: scope = %q, want %q", subType, got, want)
		}
	}
}

// Revoking the last device deletes the new types too, including the raid
// subscription keyed on to_broadcaster_user_id, and nothing of another
// broadcaster's.
func TestUnsubscribeOverlayWebhooksDeletesNewTypes(t *testing.T) {
	t.Parallel()
	existing := append(enabledAllTypes("111"), enabledAllTypes("999")...)
	f := &fakeEventSubClient{existing: existing}
	unsubscribeOverlayWebhooks(context.Background(), f, overlayCB, "111", fakeDevices{}, &fakeRewards{}, quietLogger(), nil)
	var want []string
	for _, subType := range overlaySubTypes {
		want = append(want, subType+"-111")
	}
	if got := sorted(f.deleted); got != sorted(want) {
		t.Fatalf("deleted = %s, want %s", got, sorted(want))
	}
}

func TestReconcileSkipsAlreadyEnabled(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing:  enabledAllTypes("111"),
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)
	if len(f.created) != 0 {
		t.Fatalf("nothing should be created when all enabled subs exist, got %v", f.created)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("nothing should be deleted, got %v", f.deleted)
	}
}

func TestReconcileRecreatesDisabled(t *testing.T) {
	t.Parallel()
	// A disabled overlay sub for an active broadcaster is treated as missing.
	existing := enabledAllTypes("111")
	existing[0].Status = "authorization_revoked" // the cheer sub
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing:  existing,
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)
	if len(f.created) != 1 || f.created[0] != overlayrelay.SubTypeCheer+"|111" {
		t.Fatalf("expected only the disabled cheer to be recreated, got %v", f.created)
	}
	// The disabled sub is for an active broadcaster, so it is NOT pruned.
	if len(f.deleted) != 0 {
		t.Fatalf("active broadcaster's sub must not be pruned, got %v", f.deleted)
	}
}

func TestReconcilePrunesOrphans(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			// Orphan: broadcaster 999 no longer has a device.
			sub("orphan", overlayrelay.SubTypeCheer, "999", overlayCB, twitcheventsub.StatusEnabled),
			// Enabled sub for an active broadcaster stays.
			sub("keep", overlayrelay.SubTypeCheer, "111", overlayCB, twitcheventsub.StatusEnabled),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)
	if len(f.deleted) != 1 || f.deleted[0] != "orphan" {
		t.Fatalf("expected only the orphan pruned, got %v", f.deleted)
	}
}

func TestReconcileNeverTouchesBotSubs(t *testing.T) {
	t.Parallel()
	// A bot sub (different callback) for a broadcaster with NO active device must
	// never be pruned, and an overlay-type sub on the bot callback likewise.
	botCB := "https://peanutbudderbot.com/eventsub"
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			sub("botstream", "stream.online", "999", botCB, twitcheventsub.StatusEnabled),
			sub("botcheer", overlayrelay.SubTypeCheer, "999", botCB, twitcheventsub.StatusEnabled),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger(), nil, nil)
	if len(f.deleted) != 0 {
		t.Fatalf("bot subscriptions must never be deleted, got %v", f.deleted)
	}
}

// fakeRewards is an in-memory rewardChannels.
type fakeRewards struct {
	configured map[string]bool
	err        error
}

func (f *fakeRewards) RewardConfigured(_ context.Context, ch string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.configured[ch], nil
}

func (f *fakeRewards) RewardChannels(context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []string
	for ch, on := range f.configured {
		if on {
			out = append(out, ch)
		}
	}
	sort.Strings(out)
	return out, nil
}

// fakeDevices is a deviceChecker.
type fakeDevices struct {
	has bool
	err error
}

func (f fakeDevices) HasActiveDevice(string) (bool, error) { return f.has, f.err }

func sorted(in []string) string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return fmt.Sprint(out)
}

// A broadcaster who buys coins with channel points but has no overlay device
// gets the redemption subscription only: no cheer, no power-up.
func TestReconcileRewardOnlyBroadcasterGetsRedemptionOnly(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger(), nil, nil)
	if got := sorted(f.created); got != "["+overlayrelay.SubTypeRedemption+"|222]" {
		t.Fatalf("created = %s, want only the redemption sub for 222", got)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("deleted = %v", f.deleted)
	}
}

// A broadcaster with both a device and channel points gets each type once.
func TestReconcileDeviceAndRewardNoDuplicates(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, []string{"111"}, quietLogger(), nil, nil)
	want := sorted(allTypesFor("111"))
	if got := sorted(f.created); got != want {
		t.Fatalf("created = %s, want %s", got, want)
	}
}

// After the last device goes, a channel-points broadcaster keeps the
// redemption subscription while cheer/power-up are pruned; a broadcaster who
// turned channel points off and has no device loses the redemption sub too.
func TestReconcilePrunesPerType(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			sub("cheer222", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("pu222", overlayrelay.SubTypePowerUp, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("red333", overlayrelay.SubTypeRedemption, "333", overlayCB, twitcheventsub.StatusEnabled),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger(), nil, nil)
	if got := sorted(f.deleted); got != "[cheer222 pu222 red333]" {
		t.Fatalf("deleted = %s", got)
	}
	if len(f.created) != 0 {
		t.Fatalf("created = %v (red222 already enabled)", f.created)
	}
}

// A disabled redemption sub for a channel-points broadcaster is recreated,
// not pruned.
func TestReconcileRecreatesDisabledRewardSub(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, "authorization_revoked"),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger(), nil, nil)
	if got := sorted(f.created); got != "["+overlayrelay.SubTypeRedemption+"|222]" || len(f.deleted) != 0 {
		t.Fatalf("created = %s deleted = %v", got, f.deleted)
	}
}

func TestListRewardChannels(t *testing.T) {
	t.Parallel()
	ids, ok := listRewardChannels(context.Background(), &fakeRewards{configured: map[string]bool{"b": true, "a": true, "off": false}}, quietLogger())
	if !ok || fmt.Sprint(ids) != "[a b]" {
		t.Fatalf("ids = %v ok = %v", ids, ok)
	}
	// Columns not migrated: nobody can have opted in, devices only.
	ids, ok = listRewardChannels(context.Background(), &fakeRewards{err: fmt.Errorf("load: %w", slots.ErrSchemaNotMigrated)}, quietLogger())
	if !ok || len(ids) != 0 {
		t.Fatalf("schema not migrated: ids = %v ok = %v", ids, ok)
	}
	// Any other failure: do not reconcile (would prune their subs).
	if _, ok := listRewardChannels(context.Background(), &fakeRewards{err: errors.New("db down")}, quietLogger()); ok {
		t.Fatal("a failed lookup must abort the reconcile")
	}
	if ids, ok := listRewardChannels(context.Background(), nil, quietLogger()); !ok || ids != nil {
		t.Fatalf("nil lister: ids = %v ok = %v", ids, ok)
	}
}

func TestSyncRedemptionSubscription(t *testing.T) {
	t.Parallel()
	existing := func() []twitcheventsub.EventSubSubscription {
		return []twitcheventsub.EventSubSubscription{
			sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("cheer222", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("red999", overlayrelay.SubTypeRedemption, "999", overlayCB, twitcheventsub.StatusEnabled),
			sub("botred222", overlayrelay.SubTypeRedemption, "222", "https://peanutbudderbot.com/eventsub", twitcheventsub.StatusEnabled),
		}
	}
	cases := []struct {
		name        string
		rewards     *fakeRewards
		devices     fakeDevices
		wantCreated string
		wantDeleted string
	}{
		{"configured, no device: subscribe", &fakeRewards{configured: map[string]bool{"222": true}}, fakeDevices{}, "[" + overlayrelay.SubTypeRedemption + "|222]", "[]"},
		{"configured with device: subscribe (409 is fine)", &fakeRewards{configured: map[string]bool{"222": true}}, fakeDevices{has: true}, "[" + overlayrelay.SubTypeRedemption + "|222]", "[]"},
		{"off, no device: delete only our redemption sub", &fakeRewards{}, fakeDevices{}, "[]", "[red222]"},
		{"off, device active: overlay still needs it", &fakeRewards{}, fakeDevices{has: true}, "[]", "[]"},
		{"off, device lookup fails: unchanged", &fakeRewards{}, fakeDevices{err: errors.New("db down")}, "[]", "[]"},
		{"settings lookup fails: unchanged", &fakeRewards{err: errors.New("db down")}, fakeDevices{}, "[]", "[]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeEventSubClient{subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}, existing: existing()}
			syncRedemptionSubscription(context.Background(), f, overlayCB, "222", c.rewards, c.devices, quietLogger(), nil)
			if got := sorted(f.created); got != c.wantCreated {
				t.Fatalf("created = %s, want %s", got, c.wantCreated)
			}
			if got := sorted(f.deleted); got != c.wantDeleted {
				t.Fatalf("deleted = %s, want %s", got, c.wantDeleted)
			}
		})
	}
}

func TestKeepRedemptionSubscription(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if !keepRedemptionSubscription(ctx, &fakeRewards{configured: map[string]bool{"222": true}}, "222", quietLogger()) {
		t.Fatal("a channel-points broadcaster must keep the redemption sub")
	}
	if keepRedemptionSubscription(ctx, &fakeRewards{}, "222", quietLogger()) {
		t.Fatal("channel points off: the redemption sub goes with the last device")
	}
	if !keepRedemptionSubscription(ctx, &fakeRewards{err: errors.New("db down")}, "222", quietLogger()) {
		t.Fatal("a failed lookup must keep the sub (fail safe for credits)")
	}
	if keepRedemptionSubscription(ctx, &fakeRewards{err: fmt.Errorf("x: %w", slots.ErrSchemaNotMigrated)}, "222", quietLogger()) {
		t.Fatal("columns missing: nobody opted in, nothing to keep")
	}
}
