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
}

func (f *fakeEventSubClient) ListEventSubSubscriptions(context.Context) ([]twitcheventsub.EventSubSubscription, error) {
	return f.existing, nil
}

func (f *fakeEventSubClient) DeleteEventSubSubscription(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeEventSubClient) SubscribeChannelCheer(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	f.created = append(f.created, overlayrelay.SubTypeCheer+"|"+id)
	return f.subResult, nil
}

func (f *fakeEventSubClient) SubscribeChannelPointsRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	f.created = append(f.created, overlayrelay.SubTypeRedemption+"|"+id)
	return f.subResult, nil
}

func (f *fakeEventSubClient) SubscribeCustomPowerUpRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	f.created = append(f.created, overlayrelay.SubTypePowerUp+"|"+id)
	return f.subResult, nil
}

func sub(id, subType, broadcaster, callback, status string) twitcheventsub.EventSubSubscription {
	var s twitcheventsub.EventSubSubscription
	s.ID = id
	s.Type = subType
	s.Status = status
	s.Condition.BroadcasterUserID = broadcaster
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
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger())

	sort.Strings(f.created)
	want := []string{
		overlayrelay.SubTypeCheer + "|111",
		overlayrelay.SubTypeRedemption + "|111",
		overlayrelay.SubTypePowerUp + "|111",
	}
	sort.Strings(want)
	if len(f.created) != len(want) || f.created[0] != want[0] || f.created[1] != want[1] || f.created[2] != want[2] {
		t.Fatalf("created = %v, want all overlay types for 111", f.created)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("nothing should be deleted, got %v", f.deleted)
	}
}

func TestReconcileSkipsAlreadyEnabled(t *testing.T) {
	t.Parallel()
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			sub("a", overlayrelay.SubTypeCheer, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("b", overlayrelay.SubTypeRedemption, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("c", overlayrelay.SubTypePowerUp, "111", overlayCB, twitcheventsub.StatusEnabled),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger())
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
	f := &fakeEventSubClient{
		subResult: twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted},
		existing: []twitcheventsub.EventSubSubscription{
			sub("a", overlayrelay.SubTypeCheer, "111", overlayCB, "authorization_revoked"),
			sub("b", overlayrelay.SubTypeRedemption, "111", overlayCB, twitcheventsub.StatusEnabled),
			sub("c", overlayrelay.SubTypePowerUp, "111", overlayCB, twitcheventsub.StatusEnabled),
		},
	}
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger())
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
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger())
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
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, nil, quietLogger())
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
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger())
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
	reconcileSubscriptions(context.Background(), f, overlayCB, []string{"111"}, []string{"111"}, quietLogger())
	want := sorted([]string{overlayrelay.SubTypeCheer + "|111", overlayrelay.SubTypeRedemption + "|111", overlayrelay.SubTypePowerUp + "|111"})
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
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger())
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
	reconcileSubscriptions(context.Background(), f, overlayCB, nil, []string{"222"}, quietLogger())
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
			syncRedemptionSubscription(context.Background(), f, overlayCB, "222", c.rewards, c.devices, quietLogger())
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
