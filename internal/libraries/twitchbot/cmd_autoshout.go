package twitchbot

import (
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
)

func (b *Bot) fetchAutoShoutChatters(broadcasterId, twitchLogin *string) {
	log.Printf("[Auto-Shout] Fetching chatters for %s!", *broadcasterId)

	chatters, err := b.coreAPI.GetAutoShoutChattersForChannel(broadcasterId)
	if err != nil {
		// Keep whatever is stored: an absent channel stays unloaded so a later
		// fetch can fill it, and an existing list is not wiped by an outage.
		log.Printf("failed to fetch AutoShout chatters for channel %s - %s", *broadcasterId, err.Error())
		return
	}

	log.Printf("[Auto-Shout] Chatters found: %s", chatters)

	b.autoShoutMu.Lock()
	if b.autoShout == nil {
		b.autoShout = make(map[string][]string)
	}
	b.autoShout[*twitchLogin] = chatters
	b.autoShoutMu.Unlock()
}

// maybeAutoShout shouts out chatterName in channel if they are on its
// auto-shout list, then takes them off it. chatter is the login used in the
// announcement. autoShoutMu is held only for the check and the removal, never
// across b.shoutout.
func (b *Bot) maybeAutoShout(channel, channelId, chatter, chatterName string) {
	if !b.autoShoutListed(channel, chatterName) {
		return
	}
	// Paused on the dashboard: leave them on the list, so turning AutoShout
	// back on mid-stream still shouts them out.
	if !b.activityEnabled(channelId, activity.AutoShout) {
		return
	}
	// Perform the shoutout ourselves instead of emitting "!so @user" for
	// another bot to act on: a Twitch announcement (Helix Send Chat
	// Announcement) prompting a follow, which renders with the highlighted
	// "Announcement" header. Shared with the manual !so command via
	// b.shoutout so both say exactly the same thing.
	b.shoutout(channelId, chatter)
	log.Printf("[Auto Shout] given to %s in %s", chatter, channel)
	// Persist the shout: bump shout_count and stamp this stream's key so
	// a restart mid-stream won't re-shout them. Off the message path.
	go b.incrementAutoShout(channel, chatterName)
	b.removeAutoShout(channel, chatterName)
}

// autoShoutListed reports whether chatter is on channel's loaded auto-shout
// list.
func (b *Bot) autoShoutListed(channel, chatter string) bool {
	b.autoShoutMu.Lock()
	defer b.autoShoutMu.Unlock()
	return slices.Contains(b.autoShout[channel], chatter)
}

// removeAutoShout drops chatter from channel's auto-shout list once they have
// been shouted. The index is looked up under the lock; a chatter who is no
// longer listed (e.g. the list was refetched) is a no-op.
func (b *Bot) removeAutoShout(channel, chatter string) {
	b.autoShoutMu.Lock()
	defer b.autoShoutMu.Unlock()
	list, ok := b.autoShout[channel]
	if !ok {
		return
	}
	if i := slices.Index(list, chatter); i >= 0 {
		b.autoShout[channel] = slices.Delete(list, i, i+1)
	}
}

// incrementAutoShout bumps a chatter's shout_count via core-api after the bot
// fires an auto-shoutout for them. Best-effort and meant to run in a goroutine:
// it resolves the broadcaster's Twitch id from the tracked channel list, then
// calls the increment; every failure is logged, never fatal (the shoutout has
// already gone out).
func (b *Bot) incrementAutoShout(channelLogin, chattername string) {
	tid, ok := b.channelTwitchID(channelLogin)
	if !ok {
		log.Printf("[Auto Shout] no twitch_id for channel %s; skipping shout count increment", channelLogin)
		return
	}
	id, err := strconv.Atoi(tid)
	if err != nil {
		log.Printf("[Auto Shout] invalid twitch_id %q for channel %s: %v", tid, channelLogin, err)
		return
	}
	if err := b.coreAPI.IncrementAutoShoutCount(id, chattername); err != nil {
		log.Printf("[Auto Shout] failed to increment shout count for %s in %s: %v", chattername, channelLogin, err)
	}
}

// channelTwitchID returns the broadcaster Twitch id for a channel login from the
// tracked channel list, matching case-insensitively on twitch_login.
func (b *Bot) channelTwitchID(login string) (string, bool) {
	b.channelsMu.Lock()
	defer b.channelsMu.Unlock()
	for _, ch := range b.config.Channels {
		if ch.TwitchLogin != nil && strings.EqualFold(*ch.TwitchLogin, login) && ch.TwitchID != nil && *ch.TwitchID != "" {
			return *ch.TwitchID, true
		}
	}
	return "", false
}
