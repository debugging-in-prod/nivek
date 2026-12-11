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
//
// Mod/broadcaster only; anyone else gets no reply at all. The row's min_role
// is display-only for builtins, so the gate is in the dispatcher (before the
// cooldown gate, so non-mods can't burn it) and repeated in the handler. The
// bot only parses and replies: core-api's /bot/goal endpoints own the goal
// (bitsgoals.Store). Nothing is posted unprompted: unlocks are the overlay's
// job, and there is no timer.
const goalTrigger = "!goal"

// goalCancelWord is the !goal subcommand that cancels the active goal.
const goalCancelWord = "cancel"

// Fixed replies.
const (
	goalNoneReply      = "No Bits goal is active. Set one: !goal <bits> <effect> <title>"
	goalCancelledReply = "Goal cancelled."
	goalNoActiveReply  = "No active goal."
)

// goalUsage is the one-line reply to any malformed !goal.
var goalUsage = fmt.Sprintf("Usage: !goal <bits> <effect> <title>, or !goal cancel (bits 1-%d, effect a-z 0-9 _ -, title up to %d characters)",
	bitsgoals.MaxTarget, bitsgoals.MaxTitleLen)

// goalAction is what a !goal message asks for.
type goalAction int

const (
	goalActionUsage goalAction = iota
	goalActionStatus
	goalActionCreate
	goalActionCancel
)

func isGoalCommand(msg string) bool {
	word, _ := cutWord(msg)
	return strings.EqualFold(word, goalTrigger)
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
	if s == "" || len(s) > 10 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > bitsgoals.MaxTarget {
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
