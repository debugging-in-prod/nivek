package main

import (
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

const (
	botCB     = "https://peanutbudderbot.com/eventsub"
	overlayCB = "https://peanutbudderbot.com/api/overlay/eventsub"
)

func testSub(id, typ, broadcaster, callback string) twitcheventsub.EventSubSubscription {
	var s twitcheventsub.EventSubSubscription
	s.ID = id
	s.Type = typ
	s.Status = twitcheventsub.StatusEnabled
	s.Condition.BroadcasterUserID = broadcaster
	s.Transport.Method = "webhook"
	s.Transport.Callback = callback
	return s
}

func TestFindOrphansSkipsOtherCallbacks(t *testing.T) {
	optedIn := "111"
	users := []user.User{{TwitchID: &optedIn}}
	all := []twitcheventsub.EventSubSubscription{
		testSub("kept-bot", "stream.online", "111", botCB),
		testSub("orphan-bot", "stream.online", "222", botCB),
		// Overlay-only broadcaster (never opted in to the bot): its overlay
		// subscriptions must survive -prune-orphans.
		testSub("overlay-only", "channel.cheer", "333", overlayCB),
		testSub("overlay-optedin", "channel.cheer", "111", overlayCB),
	}

	orphans, skipped := findOrphans(users, all, botCB)
	if len(orphans) != 1 || orphans[0].ID != "orphan-bot" {
		t.Fatalf("orphans = %+v, want only orphan-bot", orphans)
	}
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2", skipped)
	}
}

func TestCallbackFromEnv(t *testing.T) {
	const (
		current = "https://peanutbudderbot.com/api/eventsub"
		legacy  = "https://peanutbudderbot.com/eventsub-old"
	)
	tests := []struct {
		name         string
		env          map[string]string
		wantCallback string
		wantSource   string
		wantConflict bool
	}{
		{"neither set uses default", nil, defaultCallback, "default", false},
		{"blank values count as unset", map[string]string{callbackEnv: "  ", legacyCallbackEnv: ""}, defaultCallback, "default", false},
		{"only core-api name", map[string]string{callbackEnv: current}, current, callbackEnv, false},
		{"only legacy name", map[string]string{legacyCallbackEnv: legacy}, legacy, legacyCallbackEnv, false},
		{"both equal", map[string]string{callbackEnv: current, legacyCallbackEnv: current}, current, callbackEnv, false},
		{"both differ, core-api name wins", map[string]string{callbackEnv: current, legacyCallbackEnv: legacy}, current, callbackEnv, true},
		{"legacy set, core-api name blank", map[string]string{callbackEnv: " ", legacyCallbackEnv: legacy}, legacy, legacyCallbackEnv, false},
		{"surrounding spaces trimmed", map[string]string{callbackEnv: " " + current + " "}, current, callbackEnv, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			callback, source, conflict := callbackFromEnv(func(k string) string { return tc.env[k] })
			if callback != tc.wantCallback || source != tc.wantSource {
				t.Fatalf("callbackFromEnv = %q from %q, want %q from %q", callback, source, tc.wantCallback, tc.wantSource)
			}
			if (conflict != "") != tc.wantConflict {
				t.Fatalf("conflict = %q, want conflict=%v", conflict, tc.wantConflict)
			}
		})
	}
}

// TestFindOrphansUsesCoreAPICallback: with both env vars set to different bot
// callbacks, pruning compares against the one core-api subscribes with, so
// the bot's own orphans on that callback are found, and overlay
// subscriptions are still never touched.
func TestFindOrphansUsesCoreAPICallback(t *testing.T) {
	const legacyCB = "https://peanutbudderbot.com/eventsub-old"
	callback, _, _ := callbackFromEnv(func(k string) string {
		return map[string]string{callbackEnv: botCB, legacyCallbackEnv: legacyCB}[k]
	})
	optedIn := "111"
	users := []user.User{{TwitchID: &optedIn}}
	all := []twitcheventsub.EventSubSubscription{
		testSub("orphan-bot", "stream.online", "222", botCB),
		testSub("overlay-only", "channel.cheer", "333", overlayCB),
	}
	orphans, skipped := findOrphans(users, all, callback)
	if len(orphans) != 1 || orphans[0].ID != "orphan-bot" {
		t.Fatalf("orphans = %+v, want only orphan-bot", orphans)
	}
	if skipped != 1 {
		t.Fatalf("skipped = %d, want 1 (the overlay subscription)", skipped)
	}
}
