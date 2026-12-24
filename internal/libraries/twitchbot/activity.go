package twitchbot

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
)

// Per-channel activity switches. A streamer can turn AutoShout, !dad, !fish,
// !stalk and the Bits goal off from the dashboard; the bot checks the switch
// before it runs one. A paused activity is silent: no reply, no cooldown, no
// usage count.
//
// The switches live in core-api and are cached here for activityCacheTTL, so a
// dashboard change applies within that time without a restart. If a lookup
// fails, the last known switches stay in force, and a channel never looked up
// counts as all on, so a core-api outage can neither silence a channel nor
// un-pause one.
const (
	activityCacheTTL = 15 * time.Second
	// activityLookupTimeout bounds one lookup: it runs on a chat dispatch
	// worker, at most once per channel per activityCacheTTL.
	activityLookupTimeout = 2 * time.Second
	// activityCacheMax caps the cached channels.
	activityCacheMax = 5000
)

type activityEntry struct {
	states  activity.States // nil until a lookup succeeds (all on)
	checked time.Time       // last lookup, successful or not
}

// activityCache is safe for concurrent use. A nil *activityCache treats every
// activity as on (bare &Bot{} test fixtures).
type activityCache struct {
	mu      sync.Mutex // guards entries
	now     func() time.Time
	entries map[string]activityEntry // key: channel Twitch id
	maxSize int
}

func newActivityCache() *activityCache {
	return &activityCache{now: time.Now, entries: make(map[string]activityEntry), maxSize: activityCacheMax}
}

// get returns the cached switches and whether they are still fresh.
func (c *activityCache) get(channelID string) (activity.States, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[channelID]
	return e.states, ok && c.now().Sub(e.checked) < activityCacheTTL
}

func (c *activityCache) put(channelID string, states activity.States) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[channelID]; !ok && len(c.entries) >= c.maxSize {
		c.evictLocked()
	}
	c.entries[channelID] = activityEntry{states: states, checked: c.now()}
}

// evictLocked makes room by dropping stale entries, or any one entry if none
// is stale. An evicted channel is simply looked up again.
func (c *activityCache) evictLocked() {
	now := c.now()
	for id, e := range c.entries {
		if now.Sub(e.checked) >= activityCacheTTL {
			delete(c.entries, id)
		}
	}
	for id := range c.entries {
		if len(c.entries) < c.maxSize {
			break
		}
		delete(c.entries, id)
	}
}

// activityEnabled reports whether key is switched on in a channel (Twitch id).
func (b *Bot) activityEnabled(channelID string, key activity.Key) bool {
	if b.activities == nil || b.coreAPI == nil || channelID == "" {
		return true
	}
	states, fresh := b.activities.get(channelID)
	if !fresh {
		ctx, cancel := context.WithTimeout(context.Background(), activityLookupTimeout)
		latest, err := b.coreAPI.GetChannelActivities(ctx, channelID)
		cancel()
		if err != nil {
			log.Printf("[ACTIVITY] lookup for channel %s failed, keeping the last known switches: %v", channelID, err)
		} else {
			states = latest
		}
		b.activities.put(channelID, states)
	}
	return states.Enabled(key)
}

// triggerEnabled is activityEnabled for a builtin trigger. Commands without an
// activity switch are always on here.
func (b *Bot) triggerEnabled(channelID, trigger string) bool {
	key, ok := activity.KeyForTrigger(trigger)
	return !ok || b.activityEnabled(channelID, key)
}
