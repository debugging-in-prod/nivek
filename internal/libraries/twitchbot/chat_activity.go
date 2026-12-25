package twitchbot

import (
	"context"
	"errors"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// Chat activity temperature (issue #116): how busy each live channel's chat is,
// relayed to the streamer's overlay as live-only chat_activity frames.
//
// handleWebhookMessage records each message that passed its filters; only who
// spoke and when is kept, never the text. A background loop scores the channels
// every activityTickInterval and sends what is due to core-api. Everything lives
// in memory, for live channels only, and a failed push is dropped.
const (
	activityBucketSize = 10 * time.Second
	activityBuckets    = 6 // buckets in the 60s window
	// activityChatterCap is how many messages one chatter adds to the window, so
	// one person can't fill the widget alone.
	activityChatterCap = 3

	// activityTriggerHold is how long the level must stay at 1 to trigger.
	activityTriggerHold = 2 * time.Second
	activityCooldown    = 3 * time.Minute

	activityTickInterval = 500 * time.Millisecond
	// activityPushMinInterval spaces out a channel's pushes. Only a trigger
	// skips it.
	activityPushMinInterval = 2 * time.Second
	// activityHeartbeat is how often an unchanged level is sent again. It is
	// also how soon a newly connected overlay is noticed.
	activityHeartbeat = 10 * time.Second
	activityMinDelta  = 0.02
	// activityPushTimeout bounds one core-api call, which is an in-memory push.
	activityPushTimeout = 2 * time.Second
)

// activityBucket counts the messages of one activityBucketSize slice of time.
type activityBucket struct {
	slot      int64 // unix time / activityBucketSize
	total     int
	byChatter map[string]int
}

// channelActivity is one live channel's window, trigger and push state. Guarded
// by chatActivityTracker.mu.
type channelActivity struct {
	twitchID string
	buckets  [activityBuckets]activityBucket

	hotSince      time.Time // when the level reached 1; zero when not holding
	cooldownUntil time.Time
	// pendingTrigger is a trigger no push has carried yet.
	pendingTrigger bool

	inFlight  bool // one push at a time, so frames stay in order
	lastPush  time.Time
	lastLevel float64
	// delivered is whether an overlay took the last push. While false only the
	// heartbeat and triggers are sent.
	delivered bool
	failing   bool // the last push errored (already logged)
}

// count returns the window's messages and how many of them are chatter's.
func (a *channelActivity) count(now time.Time, chatter string) (total, own int) {
	slot := activitySlot(now)
	for i := range a.buckets {
		b := &a.buckets[i]
		if b.slot > slot-activityBuckets && b.slot <= slot {
			total += b.total
			own += b.byChatter[chatter]
		}
	}
	return total, own
}

func (a *channelActivity) add(now time.Time, chatter string) {
	slot := activitySlot(now)
	b := &a.buckets[slot%activityBuckets]
	if b.slot != slot || b.byChatter == nil {
		*b = activityBucket{slot: slot, byChatter: make(map[string]int)}
	}
	b.total++
	b.byChatter[chatter]++
}

// updateTrigger fires once the level has been at 1 for activityTriggerHold. A
// trigger only starts the cooldown: the window and level carry on. The hold
// isn't timed during the cooldown, so chat that is still busy when it ends
// triggers again activityTriggerHold later.
func (a *channelActivity) updateTrigger(now time.Time, level float64) {
	switch {
	case level < 1 || now.Before(a.cooldownUntil):
		a.hotSince = time.Time{}
	case a.hotSince.IsZero():
		a.hotSince = now
	case now.Sub(a.hotSince) >= activityTriggerHold:
		a.hotSince = time.Time{}
		a.cooldownUntil = now.Add(activityCooldown)
		a.pendingTrigger = true
	}
}

// pushDue applies the throttle.
func (a *channelActivity) pushDue(now time.Time, level float64) bool {
	since := now.Sub(a.lastPush)
	switch {
	case a.inFlight:
		return false
	case a.pendingTrigger || a.lastPush.IsZero():
		return true
	case since < activityPushMinInterval:
		return false
	case since >= activityHeartbeat:
		return true
	}
	// The epsilon keeps a change of exactly activityMinDelta from being lost to
	// float rounding.
	return a.delivered && math.Abs(level-a.lastLevel) >= activityMinDelta-1e-9
}

func activitySlot(t time.Time) int64 { return t.Unix() / int64(activityBucketSize/time.Second) }

// activityPush is one frame to send. Every push must be handed back to
// chatActivityTracker.done.
type activityPush struct {
	channel *channelActivity
	login   string
	req     overlayrelay.ActivityRequest
}

// chatActivityTracker is safe for concurrent use. A nil tracker ignores
// everything (bare &Bot{} test fixtures).
type chatActivityTracker struct {
	mu       sync.Mutex // guards channels and everything in it
	now      func() time.Time
	target   float64                     // messages per minute at level 1
	channels map[string]*channelActivity // key: lowercase login; live channels that have chatted
}

func newChatActivityTracker() *chatActivityTracker {
	return &chatActivityTracker{
		now:      time.Now,
		target:   overlayrelay.DefaultActivityTarget,
		channels: make(map[string]*channelActivity),
	}
}

// record counts one chat message. The caller has checked that the channel is
// live and that the message passed the bot's filters.
func (t *chatActivityTracker) record(login, twitchID, chatter string) {
	if t == nil || login == "" || twitchID == "" || chatter == "" {
		return
	}
	login = strings.ToLower(login)
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.channels[login]
	if a == nil {
		a = &channelActivity{twitchID: twitchID}
		t.channels[login] = a
	}
	now := t.now()
	total, own := a.count(now, chatter)
	if own >= activityChatterCap || total >= overlayrelay.MaxActivityMsgsPerMin {
		return
	}
	a.add(now, chatter)
}

// tick scores every channel and returns the pushes that are due. A channel that
// is no longer live is cleared at once, gets one last frame with level 0 and
// live false, and is forgotten.
func (t *chatActivityTracker) tick(isLive func(login string) bool) []activityPush {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	var due []activityPush
	for login, a := range t.channels {
		live := isLive(login)
		if !live {
			a.buckets = [activityBuckets]activityBucket{}
			a.hotSince, a.cooldownUntil, a.pendingTrigger = time.Time{}, time.Time{}, false
			if a.inFlight || now.Sub(a.lastPush) < activityPushMinInterval {
				continue
			}
			delete(t.channels, login)
		}
		total, _ := a.count(now, "")
		level := min(1, float64(total)/t.target)
		if live {
			a.updateTrigger(now, level)
			if !a.pushDue(now, level) {
				continue
			}
		}
		due = append(due, activityPush{channel: a, login: login, req: overlayrelay.ActivityRequest{
			ChannelTwitchID: a.twitchID,
			ActivityPayload: overlayrelay.ActivityPayload{
				Level:      level,
				MsgsPerMin: float64(total),
				Target:     t.target,
				Triggered:  a.pendingTrigger,
				Cooldown:   now.Before(a.cooldownUntil),
				Live:       live,
			},
		}})
		a.inFlight, a.pendingTrigger = true, false
		a.lastPush, a.lastLevel = now, level
	}
	return due
}

// done records how a push went. It is never retried, not even a trigger: a
// timeout doesn't mean the overlay missed it, and a repeat would fire twice.
func (t *chatActivityTracker) done(p activityPush, delivered bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil && !p.channel.failing {
		log.Printf("[OVERLAY] [%s] chat activity not sent (further failures not logged until one succeeds): %v", p.login, err)
	}
	p.channel.inFlight = false
	p.channel.delivered = delivered
	p.channel.failing = err != nil
}

// recordChatActivity counts a message that passed handleWebhookMessage's
// filters, if its channel is live. "!" commands count like any other message.
func (b *Bot) recordChatActivity(message *chatMessageEvent) {
	if b.chatActivity == nil || !b.knownLive(message.BroadcasterUserLogin) {
		return
	}
	b.chatActivity.record(message.BroadcasterUserLogin, message.BroadcasterUserId, message.ChatterUserId)
}

// knownLive reports whether EventSub/boot state says a channel is live. Unknown
// counts as offline.
func (b *Bot) knownLive(login string) bool {
	b.liveMu.Lock()
	defer b.liveMu.Unlock()
	return b.live[strings.ToLower(login)]
}

// runChatActivityLoop scores and relays chat activity until ctx is done.
func (b *Bot) runChatActivityLoop(ctx context.Context) {
	if b.chatActivity == nil || b.coreAPI == nil {
		return
	}
	ticker := time.NewTicker(activityTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.relayChatActivity(ctx)
		}
	}
}

// relayChatActivity runs one tick. Each push gets its own goroutine, at most one
// per live channel, so a slow core-api can't delay another channel's trigger.
func (b *Bot) relayChatActivity(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[OVERLAY] chat activity panic recovered: %v", r)
		}
	}()
	for _, p := range b.chatActivity.tick(b.knownLive) {
		go b.pushChatActivity(ctx, p)
	}
}

func (b *Bot) pushChatActivity(ctx context.Context, p activityPush) {
	delivered, err := false, errors.New("push panicked")
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[OVERLAY] [%s] chat activity push panic recovered: %v", p.login, r)
		}
		b.chatActivity.done(p, delivered, err)
	}()
	ctx, cancel := context.WithTimeout(ctx, activityPushTimeout)
	defer cancel()
	var resp overlayrelay.ActivityResponse
	resp, err = b.coreAPI.PushOverlayActivity(ctx, p.req)
	delivered = resp.Delivered
}
