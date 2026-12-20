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
