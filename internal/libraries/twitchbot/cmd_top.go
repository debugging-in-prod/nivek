package twitchbot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

const (
	// topMaxNameRunes caps one chatter name on the !top line. Twitch logins
	// are at most 25 characters; the stored column allows 50, so a longer
	// value is cut rather than trusted.
	topMaxNameRunes = 25
	// topReplyBudget is the most runes buildTopReply will produce. It stays
	// under maxChatReplyLen (the sanitiser's hard cap) so a full board is
	// never cut mid-entry; entries that don't fit are dropped whole.
	topReplyBudget = 400
)

// handleTopCommand implements !top: one line with the channel's top
// slots.LeaderboardSize balances. Read-only (core-api creates no balance rows
// for it). Errors are logged and silent. Dispatch, and therefore the central
// cooldown gate (commandAllowed, with cooldown_secs from the command row),
// happens before this runs.
func (b *Bot) handleTopCommand(message *chatMessageEvent) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.CurrencyTop(ctx, message.BroadcasterUserId)
	if err != nil {
		log.Printf("[SLOTS] [%s] top failed: %v", message.BroadcasterUserLogin, err)
		return
	}
	b.say(message.BroadcasterUserId, buildTopReply(res))
}

// buildTopReply formats the leaderboard as one line:
//
//	Top coins: 1. alice 540, 2. bob 300, 3. carol 120
//
// Places are the order core-api returns (balance desc, then the balance that
// changed least recently, then chatter id), numbered 1..N. Tied chatters get consecutive
// numbers rather than a shared one: simpler, and the order is still
// deterministic. Names are logins without "@" so the line pings nobody. An
// empty board (nobody above 0) gets a short nudge toward !slots instead.
func buildTopReply(res slots.LeaderboardResponse) string {
	return buildTopReplyWithin(res, topReplyBudget)
}

// buildTopReplyWithin is buildTopReply with an explicit rune budget. Entries
// after the first are dropped whole once the next one would exceed it. With
// LeaderboardSize entries and the current name/unit caps the budget is never
// reached; it is a backstop if those limits grow.
func buildTopReplyWithin(res slots.LeaderboardResponse, budget int) string {
	unit := orDefault(res.UnitName, slots.DefaultUnitName)
	if len(res.Entries) == 0 {
		return fmt.Sprintf("Nobody has any %s yet. Try !slots.", unit)
	}

	var sb strings.Builder
	sb.WriteString("Top ")
	sb.WriteString(unit)
	sb.WriteString(":")
	n := 0
	for i, e := range res.Entries {
		if i >= slots.LeaderboardSize {
			break
		}
		sep := ","
		if n == 0 {
			sep = ""
		}
		entry := fmt.Sprintf("%s %d. %s %d", sep, n+1, topName(e.ChatterLogin), e.Balance)
		if n > 0 && utf8.RuneCountInString(sb.String())+utf8.RuneCountInString(entry) > budget {
			break
		}
		sb.WriteString(entry)
		n++
	}
	return sb.String()
}

// topName is a chatter name fit for the !top line: whitespace-free and at
// most topMaxNameRunes runes (cut with "…").
func topName(login string) string {
	name := strings.Join(strings.Fields(login), "")
	if name == "" {
		return "?"
	}
	if r := []rune(name); len(r) > topMaxNameRunes {
		return string(r[:topMaxNameRunes-1]) + "…"
	}
	return name
}
