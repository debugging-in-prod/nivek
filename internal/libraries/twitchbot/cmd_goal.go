package twitchbot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
)

// goalTrigger manages the channel's group Bits goal from chat:
//
//	!goal                          show the active goal (or a recent unlock)
//	!goal <bits> <effect> <title>  start a goal, e.g. "!goal 500 chaos Chaos Mode"
//	!goal cancel                   cancel the active goal
//	!goal add <bits>               broadcaster only: add test Bits to the
//	                               active goal (no real Bits, no EventSub)
//
// Mod/broadcaster only; anyone else gets no reply at all. "!goal add" is
// broadcaster only: mods get no reply either. The row's min_role is
// display-only for builtins, so the gate is in the dispatcher
// (goalRoleAllowed, before the cooldown gate, so others can't burn it) and
// repeated in the handler. The bot only parses and replies: core-api's
// /bot/goal endpoints own the goal (bitsgoals.Store). Nothing is posted
// unprompted: unlocks are the overlay's job, and there is no timer.
const goalTrigger = "!goal"

// goalCancelWord is the !goal subcommand that cancels the active goal.
const goalCancelWord = "cancel"

// goalAddWord is the broadcaster-only !goal subcommand that adds test Bits to
// the active goal. A create's bits must be digits, so "add" is never a
// create.
const goalAddWord = "add"

// Fixed replies.
const (
	goalNoneReply      = "No Bits goal is active. Set one: !goal <bits> <effect> <title>"
	goalCancelledReply = "Goal cancelled."
	goalNoActiveReply  = "No active goal."
)

// goalUsage is the one-line reply to any malformed !goal.
var goalUsage = fmt.Sprintf("Usage: !goal <bits> <effect> <title>, or !goal cancel (bits 1-%d, effect a-z 0-9 _ -, title up to %d characters)",
	bitsgoals.MaxTarget, bitsgoals.MaxTitleLen)

// goalAddUsage is the one-line reply to a malformed !goal add (broadcaster
// only). The cap is bitsgoals.MaxManualAdd, the largest goal target.
var goalAddUsage = fmt.Sprintf("Usage: !goal add <bits> (test Bits for the active goal, 1-%d)", bitsgoals.MaxManualAdd)

// goalAction is what a !goal message asks for.
type goalAction int

const (
	goalActionUsage goalAction = iota
	goalActionStatus
	goalActionCreate
	goalActionCancel
	goalActionAdd
)

func isGoalCommand(msg string) bool {
	word, _ := cutWord(msg)
	return strings.EqualFold(word, goalTrigger)
}

// isGoalAddCommand reports whether raw is "!goal add ..." (any arguments,
// valid or not): the broadcaster-only subcommand.
func isGoalAddCommand(raw string) bool {
	head, rest := cutWord(raw)
	if !strings.EqualFold(head, goalTrigger) {
		return false
	}
	sub, _ := cutWord(rest)
	return strings.EqualFold(sub, goalAddWord)
}

// isBroadcaster reports whether the chatter is the channel's broadcaster
// (Twitch user id match; badges are not trusted for this).
func isBroadcaster(message *chatMessageEvent) bool {
	return message.ChatterUserId != "" && message.ChatterUserId == message.BroadcasterUserId
}

// goalRoleAllowed is the !goal role check, run before the cooldown gate:
// "!goal add" needs the broadcaster, every other !goal a mod or the
// broadcaster. Anyone else gets no reply.
func goalRoleAllowed(message *chatMessageEvent) bool {
	if isGoalAddCommand(message.Message.Text) {
		return isBroadcaster(message)
	}
	return isModOrBroadcaster(message)
}

// parseGoalAdd parses the amount of "!goal add <bits>": exactly one argument,
// plain decimal digits within 1..bitsgoals.MaxManualAdd. Anything else
// (missing, zero, negative, non-numeric, over the cap, extra words) is !ok.
func parseGoalAdd(raw string) (int64, bool) {
	_, rest := cutWord(raw) // !goal
	_, rest = cutWord(rest) // add
	amount, extra := cutWord(rest)
	if strings.TrimSpace(extra) != "" {
		return 0, false
	}
	return parsePositiveBits(amount, bitsgoals.MaxManualAdd)
}

// goalActive reports whether !goal is seeded and enabled. Until the seed row
// exists the handler stays inactive and the message is treated like any other.
func (b *Bot) goalActive() bool {
	_, ok := b.lookupCommand(goalTrigger)
	return ok
}

// parseGoalArgs parses the raw (case-preserved) text of a !goal message. Only
// a message that starts with !goal carries arguments; a !goal later in a line
// (reached through the word scan) is a plain status request, so free text
// after it can never create or cancel anything. For goalActionCreate the
// returned request is already normalised (bitsgoals.NormalizeCreateRequest)
// except for the channel id, which the caller fills in.
func parseGoalArgs(raw string) (goalAction, bitsgoals.CreateRequest) {
	head, rest := cutWord(raw)
	if !strings.EqualFold(head, goalTrigger) {
		return goalActionStatus, bitsgoals.CreateRequest{}
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return goalActionStatus, bitsgoals.CreateRequest{}
	}
	first, after := cutWord(rest)
	if strings.EqualFold(first, goalCancelWord) {
		if strings.TrimSpace(after) != "" {
			return goalActionUsage, bitsgoals.CreateRequest{}
		}
		return goalActionCancel, bitsgoals.CreateRequest{}
	}
	if strings.EqualFold(first, goalAddWord) {
		// The amount is parsed (and its usage line chosen) by the handler,
		// after the broadcaster check.
		return goalActionAdd, bitsgoals.CreateRequest{}
	}

	target, ok := parseGoalTarget(first)
	if !ok {
		return goalActionUsage, bitsgoals.CreateRequest{}
	}
	key, title := cutWord(after)
	// The channel id is a placeholder here so the shared rule can check the
	// other fields; the handler sets the real one.
	req, err := bitsgoals.NormalizeCreateRequest(bitsgoals.CreateRequest{
		ChannelTwitchID: "0", Target: target, EffectKey: key, Title: title,
	})
	if err != nil {
		return goalActionUsage, bitsgoals.CreateRequest{}
	}
	req.ChannelTwitchID = ""
	return goalActionCreate, req
}

// parseGoalTarget accepts plain decimal digits only ("500"; not "+500",
// "5e2" or "1,000") within 1..bitsgoals.MaxTarget.
func parseGoalTarget(s string) (int64, bool) {
	return parsePositiveBits(s, bitsgoals.MaxTarget)
}

// parsePositiveBits accepts plain decimal digits only within 1..maxBits
// (maxBits is at most bitsgoals.MaxTarget, 10 digits).
func parsePositiveBits(s string, maxBits int64) (int64, bool) {
	if s == "" || len(s) > 10 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > maxBits {
		return 0, false
	}
	return n, true
}

// handleGoalCommand runs a !goal message. The dispatcher has already applied
// the mod check and the central cooldown gate (commandAllowed, with
// cooldown_secs from the row); the mod check is repeated here so the handler
// is silent for non-mods on any dispatch path. Every reply is one line
// through say() (sanitised there). A core-api failure is logged and silent.
func (b *Bot) handleGoalCommand(message *chatMessageEvent) {
	if !isModOrBroadcaster(message) || message.BroadcasterUserId == "" {
		return
	}
	channelID := message.BroadcasterUserId
	channel := message.BroadcasterUserLogin

	action, req := parseGoalArgs(message.Message.Text)
	if action == goalActionAdd {
		b.handleGoalAdd(message)
		return
	}
	if action == goalActionUsage {
		b.say(channelID, goalUsage)
		return
	}
	if b.coreAPI == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()

	var reply string
	switch action {
	case goalActionStatus:
		st, err := b.coreAPI.GoalStatus(ctx, channelID)
		if err != nil {
			log.Printf("[GOAL] [%s] status failed: %v", channel, err)
			return
		}
		reply = buildGoalStatusReply(st)
	case goalActionCreate:
		req.ChannelTwitchID = channelID
		res, err := b.coreAPI.GoalCreate(ctx, req)
		if err != nil {
			log.Printf("[GOAL] [%s] create by %s failed: %v", channel, message.ChatterUserLogin, err)
			return
		}
		reply = buildGoalCreateReply(res, req)
		if res.Status == bitsgoals.CreateStatusCreated {
			log.Printf("[GOAL] [%s] %s set a %d Bits goal (effect %s)", channel, message.ChatterUserLogin, req.Target, req.EffectKey)
		}
	case goalActionCancel:
		res, err := b.coreAPI.GoalCancel(ctx, channelID)
		if err != nil {
			log.Printf("[GOAL] [%s] cancel by %s failed: %v", channel, message.ChatterUserLogin, err)
			return
		}
		reply = buildGoalCancelReply(res)
		if res.Status == bitsgoals.CancelStatusDone {
			log.Printf("[GOAL] [%s] %s cancelled the goal", channel, message.ChatterUserLogin)
		}
	}
	if reply == "" {
		log.Printf("[GOAL] [%s] unexpected core-api response; staying silent", channel)
		return
	}
	b.say(channelID, reply)
}

// handleGoalAdd runs "!goal add <bits>": broadcaster only (a mod or viewer
// gets no reply, checked again here for any dispatch path), at most one reply.
// A malformed amount gets goalAddUsage without calling core-api. The chat
// message id is the idempotency key, so a redelivered message counts once
// (and stays silent). A core-api failure is logged and silent.
func (b *Bot) handleGoalAdd(message *chatMessageEvent) {
	if !isBroadcaster(message) {
		return
	}
	channelID := message.BroadcasterUserId
	channel := message.BroadcasterUserLogin

	bits, ok := parseGoalAdd(message.Message.Text)
	if !ok {
		b.say(channelID, goalAddUsage)
		return
	}
	if b.coreAPI == nil {
		return
	}
	if message.MessageId == "" {
		log.Printf("[GOAL] [%s] add without a message id; staying silent", channel)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.GoalAdd(ctx, bitsgoals.AddRequest{
		ChannelTwitchID: channelID, Bits: bits, MessageID: message.MessageId,
	})
	if err != nil {
		log.Printf("[GOAL] [%s] add %d by %s failed: %v", channel, bits, message.ChatterUserLogin, err)
		return
	}
	if res.Status == bitsgoals.AddStatusDuplicate {
		log.Printf("[GOAL] [%s] add for message %s already counted; staying silent", channel, message.MessageId)
		return
	}
	reply := buildGoalAddReply(res, bits)
	if reply == "" {
		log.Printf("[GOAL] [%s] unexpected core-api add response; staying silent", channel)
		return
	}
	if res.Status == bitsgoals.AddStatusAdded {
		log.Printf("[GOAL] [%s] %s added %d test Bits (unlocked: %v)", channel, message.ChatterUserLogin, bits, res.Unlocked)
	}
	b.say(channelID, reply)
}

// buildGoalAddReply formats the outcome of !goal add <bits>:
//
//	Test add +100: Chaos Mode 350/500 Bits (70%).
//	Test add +300: Chaos Mode unlocked (550/500 Bits)!
//	No Bits goal is active. Set one: !goal <bits> <effect> <title>
//
// "duplicate" and an unknown status return "" (the caller stays silent).
func buildGoalAddReply(res bitsgoals.AddResponse, bits int64) string {
	switch res.Status {
	case bitsgoals.AddStatusNone:
		return goalNoneReply
	case bitsgoals.AddStatusAdded:
		g := res.Goal
		if g == nil {
			return fmt.Sprintf("Test add +%d counted.", bits)
		}
		if res.Unlocked || g.Status == bitsgoals.StatusUnlocked {
			return fmt.Sprintf("Test add +%d: %s unlocked (%d/%d Bits)!", bits, g.Title, g.Current, g.Target)
		}
		pct := int64(0)
		if g.Target > 0 {
			pct = min(g.Current*100/g.Target, 100)
		}
		return fmt.Sprintf("Test add +%d: %s %d/%d Bits (%d%%).", bits, g.Title, g.Current, g.Target, pct)
	}
	return ""
}

// buildGoalStatusReply formats a bare !goal:
//
//	Goal: Chaos Mode 250/500 Bits (50%). Top: alice 120, Anonymous 90, bob 80
//	Goal unlocked: Chaos Mode (520/500)
//	No Bits goal is active. Set one: !goal <bits> <effect> <title>
//
// The percentage is rounded down (an active goal is always below 100%). Top
// shows at most bitsgoals.ChatTopContributors names, logins without "@" so the
// line pings nobody; the anonymous pool is labelled "Anonymous".
func buildGoalStatusReply(st bitsgoals.StatusResponse) string {
	g := st.Goal
	if g == nil {
		return goalNoneReply
	}
	if g.Status == bitsgoals.StatusUnlocked {
		return fmt.Sprintf("Goal unlocked: %s (%d/%d)", g.Title, g.Current, g.Target)
	}
	if g.Status != bitsgoals.StatusActive {
		return goalNoneReply
	}

	pct := int64(0)
	if g.Target > 0 {
		pct = min(g.Current*100/g.Target, 100)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Goal: %s %d/%d Bits (%d%%).", g.Title, g.Current, g.Target, pct)
	for i, c := range st.Top {
		if i >= bitsgoals.ChatTopContributors {
			break
		}
		if i == 0 {
			sb.WriteString(" Top: ")
		} else {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "%s %d", topName(c.DisplayName()), c.Bits)
	}
	return sb.String()
}

// buildGoalCreateReply formats the outcome of !goal <bits> <effect> <title>.
// An unknown status returns "" (the caller stays silent).
func buildGoalCreateReply(res bitsgoals.CreateResponse, req bitsgoals.CreateRequest) string {
	switch res.Status {
	case bitsgoals.CreateStatusCreated:
		title, target := req.Title, req.Target
		if res.Goal != nil {
			title, target = res.Goal.Title, res.Goal.Target
		}
		return fmt.Sprintf("Goal set: %s, %d Bits.", title, target)
	case bitsgoals.CreateStatusExists:
		if res.Goal != nil {
			return fmt.Sprintf("A goal is already active (%d/%d). !goal cancel first.", res.Goal.Current, res.Goal.Target)
		}
		return "A goal is already active. !goal cancel first."
	}
	return ""
}

// buildGoalCancelReply formats the outcome of !goal cancel. An unknown status
// returns "" (the caller stays silent).
func buildGoalCancelReply(res bitsgoals.CancelResponse) string {
	switch res.Status {
	case bitsgoals.CancelStatusDone:
		return goalCancelledReply
	case bitsgoals.CancelStatusNone:
		return goalNoActiveReply
	}
	return ""
}
