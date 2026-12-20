package overlay

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

// statefulTwitch is a goroutine-safe fake of Twitch's EventSub subscription
// store: create adds a subscription (409 when type+broadcaster already
// exists, as Twitch does), delete removes it. onDelete, when set, runs before
// a delete is applied, so a test can pause a job mid-delete.
type statefulTwitch struct {
	twitcheventsub.TwitchEventSubClient

	mu     sync.Mutex
	subs   map[string]twitcheventsub.EventSubSubscription // by id
	nextID int

	onDelete func(id string)
}

func newStatefulTwitch(initial ...twitcheventsub.EventSubSubscription) *statefulTwitch {
	f := &statefulTwitch{subs: map[string]twitcheventsub.EventSubSubscription{}}
	for _, s := range initial {
		f.subs[s.ID] = s
	}
	return f
}

func (f *statefulTwitch) create(subType, broadcaster string) (twitcheventsub.SubscribeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.subs {
		if s.Type == subType && s.OwnerUserID() == broadcaster {
			return twitcheventsub.SubscribeResult{StatusCode: http.StatusConflict}, nil
		}
	}
	f.nextID++
	id := fmt.Sprintf("new%d", f.nextID)
	// Like Twitch, a new webhook subscription waits for its callback to be
	// verified; nothing in these tests answers the challenge.
	f.subs[id] = sub(id, subType, broadcaster, overlayCB, "webhook_callback_verification_pending")
	return twitcheventsub.SubscribeResult{StatusCode: http.StatusAccepted}, nil
}

func (f *statefulTwitch) SubscribeChannelCheer(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeCheer, id)
}

func (f *statefulTwitch) SubscribeChannelPointsRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeRedemption, id)
}

func (f *statefulTwitch) SubscribeCustomPowerUpRedemptionAdd(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypePowerUp, id)
}

func (f *statefulTwitch) SubscribeChannelFollow(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeFollow, id)
}

func (f *statefulTwitch) SubscribeChannelSubscribe(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeSubscribe, id)
}

func (f *statefulTwitch) SubscribeChannelSubscriptionGift(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeSubGift, id)
}

func (f *statefulTwitch) SubscribeChannelSubscriptionMessage(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeResub, id)
}

func (f *statefulTwitch) SubscribeChannelRaidIncoming(_ context.Context, id string) (twitcheventsub.SubscribeResult, error) {
	return f.create(overlayrelay.SubTypeRaid, id)
}

func (f *statefulTwitch) ListEventSubSubscriptions(context.Context) ([]twitcheventsub.EventSubSubscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]twitcheventsub.EventSubSubscription, 0, len(f.subs))
	for _, s := range f.subs {
		out = append(out, s)
	}
	return out, nil
}

func (f *statefulTwitch) DeleteEventSubSubscription(_ context.Context, id string) error {
	if f.onDelete != nil {
		f.onDelete(id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.subs, id)
	return nil
}

// types returns the sorted subscription types present for broadcaster.
func (f *statefulTwitch) types(broadcaster string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.subs {
		if s.OwnerUserID() == broadcaster {
			out = append(out, s.Type)
		}
	}
	sort.Strings(out)
	return fmt.Sprint(out)
}

// enabledTypes returns the sorted subscription types Twitch holds with status
// "enabled" for broadcaster.
func (f *statefulTwitch) enabledTypes(broadcaster string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.subs {
		if s.OwnerUserID() == broadcaster && s.Status == twitcheventsub.StatusEnabled {
			out = append(out, s.Type)
		}
	}
	sort.Strings(out)
	return fmt.Sprint(out)
}

// liveState is the DB state the jobs read (devices and channel-points
// settings), mutable from the test goroutine.
type liveState struct {
	mu        sync.Mutex
	hasDevice bool
	reward    bool
}

func (s *liveState) HasActiveDevice(string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasDevice, nil
}

func (s *liveState) RewardConfigured(context.Context, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reward, nil
}

func (s *liveState) RewardChannels(context.Context) ([]string, error) { return nil, nil }

func (s *liveState) set(hasDevice, reward bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hasDevice, s.reward = hasDevice, reward
}

// pauseFirstDelete makes the first delete block until release is closed, and
// closes paused once it is blocked.
func pauseFirstDelete(f *statefulTwitch) (paused, release chan struct{}) {
	paused, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.onDelete = func(string) {
		once.Do(func() {
			close(paused)
			<-release
		})
	}
	return paused, release
}

// race runs job A (which pauses in its first delete), then, while A is
// paused, applies a DB write and starts job B, gives B a moment to run (it
// must block on the broadcaster's lock), and lets A finish. Without the lock,
// B's create would land before A's delete and be lost.
func race(t *testing.T, locks *overlayrelay.KeyedMutex, f *statefulTwitch, jobA func(context.Context), write func(), jobB func(context.Context)) {
	t.Helper()
	paused, release := pauseFirstDelete(f)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		runSubscriptionJob(quietLogger(), "job A", locks, "222", jobA)
	}()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("job A never reached its delete")
	}
	write()
	go func() {
		defer wg.Done()
		runSubscriptionJob(quietLogger(), "job B", locks, "222", jobB)
	}()
	time.Sleep(20 * time.Millisecond) // let B reach the lock (or, unlocked, race ahead)
	close(release)
	wg.Wait()
}

// A revoke that decided to delete the redemption subscription (channel points
// off, no device) must not drop it when a settings save turning channel
// points on runs concurrently.
func TestSubscriptionLockRevokeVsSettingsOn(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	state := &liveState{}
	f := newStatefulTwitch(
		sub("cheer222", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
		sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
		sub("pu222", overlayrelay.SubTypePowerUp, "222", overlayCB, twitcheventsub.StatusEnabled),
	)
	race(t, locks, f,
		func(ctx context.Context) {
			unsubscribeOverlayWebhooks(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
		},
		func() { state.set(false, true) },
		func(ctx context.Context) {
			syncRedemptionSubscription(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
		},
	)
	if got, want := f.types("222"), fmt.Sprint([]string{overlayrelay.SubTypeRedemption}); got != want {
		t.Fatalf("subs for 222 = %s, want %s (redemption kept for channel points, overlay types gone)", got, want)
	}
}

// A revoke of the last device must not drop the subscriptions a device minted
// meanwhile needs.
func TestSubscriptionLockRevokeVsMint(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	state := &liveState{}
	f := newStatefulTwitch(
		sub("cheer222", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
		sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
		sub("pu222", overlayrelay.SubTypePowerUp, "222", overlayCB, twitcheventsub.StatusEnabled),
	)
	race(t, locks, f,
		func(ctx context.Context) {
			unsubscribeOverlayWebhooks(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
		},
		func() { state.set(true, false) },
		func(ctx context.Context) { subscribeOverlayWebhooks(ctx, f, overlayCB, "222", quietLogger(), nil) },
	)
	want := append([]string(nil), overlaySubTypes...)
	sort.Strings(want)
	if got := f.types("222"); got != fmt.Sprint(want) {
		t.Fatalf("subs for 222 = %s, want every overlay type for the new device", got)
	}
}

// A settings save turning channel points off must not drop the redemption
// subscription a device minted meanwhile needs.
func TestSubscriptionLockSettingsOffVsMint(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	state := &liveState{}
	f := newStatefulTwitch(sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled))
	race(t, locks, f,
		func(ctx context.Context) {
			syncRedemptionSubscription(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
		},
		func() { state.set(true, false) },
		func(ctx context.Context) { subscribeOverlayWebhooks(ctx, f, overlayCB, "222", quietLogger(), nil) },
	)
	want := append([]string(nil), overlaySubTypes...)
	sort.Strings(want)
	if got := f.types("222"); got != fmt.Sprint(want) {
		t.Fatalf("subs for 222 = %s, want every overlay type", got)
	}
}

// Many concurrent mint / revoke / settings jobs for one broadcaster, with the
// state settling at "device active": whatever the interleaving, the job that
// runs last sees the final state, so every overlay type exists at the end.
// Run under -race this also checks the jobs share no unguarded state.
func TestSubscriptionLockConvergesUnderConcurrency(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	state := &liveState{}
	f := newStatefulTwitch()
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			runSubscriptionJob(quietLogger(), "revoke", locks, "222", func(ctx context.Context) {
				unsubscribeOverlayWebhooks(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
			})
		}()
		go func() {
			defer wg.Done()
			runSubscriptionJob(quietLogger(), "sync", locks, "222", func(ctx context.Context) {
				syncRedemptionSubscription(ctx, f, overlayCB, "222", state, state, quietLogger(), nil)
			})
		}()
		go func() {
			defer wg.Done()
			runSubscriptionJob(quietLogger(), "mint", locks, "222", func(ctx context.Context) {
				subscribeOverlayWebhooks(ctx, f, overlayCB, "222", quietLogger(), nil)
			})
		}()
	}
	state.set(true, false)
	// One more mint after the final write, as the real mint endpoint does
	// after writing the device row.
	wg.Add(1)
	go func() {
		defer wg.Done()
		runSubscriptionJob(quietLogger(), "final mint", locks, "222", func(ctx context.Context) {
			subscribeOverlayWebhooks(ctx, f, overlayCB, "222", quietLogger(), nil)
		})
	}()
	wg.Wait()
	want := append([]string(nil), overlaySubTypes...)
	sort.Strings(want)
	if got := f.types("222"); got != fmt.Sprint(want) {
		t.Fatalf("subs for 222 = %s, want every overlay type", got)
	}
}

// Jobs for different broadcasters do not wait on each other.
func TestSubscriptionLockPerBroadcaster(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	hold := make(chan struct{})
	started := make(chan struct{})
	go runSubscriptionJob(quietLogger(), "holder", locks, "111", func(context.Context) {
		close(started)
		<-hold
	})
	<-started
	done := make(chan struct{})
	go runSubscriptionJob(quietLogger(), "other", locks, "222", func(context.Context) { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a job for another broadcaster blocked on 111's lock")
	}
	close(hold)
}

// A panicking job releases the lock and does not crash the process.
func TestSubscriptionJobPanicReleasesLock(t *testing.T) {
	t.Parallel()
	locks := NewSubscriptionLocks()
	runSubscriptionJob(quietLogger(), "boom", locks, "222", func(context.Context) { panic("boom") })
	done := make(chan struct{})
	go runSubscriptionJob(quietLogger(), "after", locks, "222", func(context.Context) { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("lock still held after a panicking job")
	}
}

// unsubscribeOverlayWebhooks re-checks state right before deleting.
func TestUnsubscribeOverlayWebhooksRechecks(t *testing.T) {
	t.Parallel()
	all := func() []twitcheventsub.EventSubSubscription {
		return []twitcheventsub.EventSubSubscription{
			sub("cheer222", overlayrelay.SubTypeCheer, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("red222", overlayrelay.SubTypeRedemption, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("pu222", overlayrelay.SubTypePowerUp, "222", overlayCB, twitcheventsub.StatusEnabled),
			sub("red999", overlayrelay.SubTypeRedemption, "999", overlayCB, twitcheventsub.StatusEnabled),
			sub("botred222", overlayrelay.SubTypeRedemption, "222", "https://peanutbudderbot.com/eventsub", twitcheventsub.StatusEnabled),
		}
	}
	cases := []struct {
		name        string
		rewards     *fakeRewards
		devices     fakeDevices
		wantDeleted string
	}{
		{"no device, channel points off: delete all ours", &fakeRewards{}, fakeDevices{}, "[cheer222 pu222 red222]"},
		{"no device, channel points on: keep redemption", &fakeRewards{configured: map[string]bool{"222": true}}, fakeDevices{}, "[cheer222 pu222]"},
		{"device active again: keep everything", &fakeRewards{}, fakeDevices{has: true}, "[]"},
		{"device lookup fails: keep everything", &fakeRewards{}, fakeDevices{err: fmt.Errorf("db down")}, "[]"},
		{"settings lookup fails: keep redemption", &fakeRewards{err: fmt.Errorf("db down")}, fakeDevices{}, "[cheer222 pu222]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeEventSubClient{existing: all()}
			unsubscribeOverlayWebhooks(context.Background(), f, overlayCB, "222", c.devices, c.rewards, quietLogger(), nil)
			if got := sorted(f.deleted); got != c.wantDeleted {
				t.Fatalf("deleted = %s, want %s", got, c.wantDeleted)
			}
		})
	}
}
