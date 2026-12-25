package twitchbot

import (
	"encoding/json"
	"log"
	"strings"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
)

type chatMessageEvent struct {
	BroadcasterUserId    string          `json:"broadcaster_user_id"`
	BroadcasterUserLogin string          `json:"broadcaster_user_login"`
	BroadcasterUserName  string          `json:"broadcaster_user_name"`
	ChatterUserId        string          `json:"chatter_user_id"`
	ChatterUserLogin     string          `json:"chatter_user_login"`
	ChatterUserName      string          `json:"chatter_user_name"`
	MessageId            string          `json:"message_id"`
	Message              chatMessageBody `json:"message"`
	Color                string          `json:"color"`
	Badges               []badges        `json:"badges"`
	// Badges example content:
	// [
	//   {
	//     "set_id": "moderator",
	//     "id": "1",
	//     "info": ""
	//   },
	//   {
	//     "set_id": "subscriber",
	//     "id": "12",
	//     "info": "16"
	//   },
	//   {
	//     "set_id": "sub-gifter",
	//     "id": "1",
	//     "info": ""
	//   }
	// ],
	MessageType                 string     `json:"message_type"`
	Cheer                       *chatCheer `json:"cheer,omitempty"`
	Reply                       *chatReply `json:"reply,omitempty"`
	ChannelPointsCustomRewardId *string    `json:"channel_points_custom_reward_id,omitempty"`
	// Shared Chat: set when the message was sent in another channel of a
	// shared session and relayed to this one; null for ordinary messages.
	SourceBroadcasterUserId    *string  `json:"source_broadcaster_user_id,omitempty"`
	SourceBroadcasterUserLogin *string  `json:"source_broadcaster_user_login,omitempty"`
	SourceBroadcasterUserName  *string  `json:"source_broadcaster_user_name,omitempty"`
	SourceMessageId            *string  `json:"source_message_id,omitempty"`
	SourceBadges               []badges `json:"source_badges,omitempty"`

	// matchedTrigger is the command word the dispatcher matched, set just before
	// a handler runs. Not part of the Twitch payload -- it exists so a handler
	// can find its own arguments in a message that may contain several commands.
	matchedTrigger string
}

type badges struct {
	SetId string `json:"set_id"`
	Id    string `json:"id"`
	Info  string `json:"info"`
}

// chatCheer is the "cheer" object of a channel.chat.message event (null unless
// the message carried bits).
type chatCheer struct {
	Bits int `json:"bits"`
}

// chatReply is the "reply" object of a channel.chat.message event (null unless
// the message is a reply).
type chatReply struct {
	ParentMessageId   string `json:"parent_message_id"`
	ParentMessageBody string `json:"parent_message_body"`
	ParentUserId      string `json:"parent_user_id"`
	ParentUserName    string `json:"parent_user_name"`
	ParentUserLogin   string `json:"parent_user_login"`
	ThreadMessageId   string `json:"thread_message_id"`
	ThreadUserId      string `json:"thread_user_id"`
	ThreadUserName    string `json:"thread_user_name"`
	ThreadUserLogin   string `json:"thread_user_login"`
}

// isForeignSharedChat reports whether the message was sent in another channel
// of a Shared Chat session and only relayed to this one. The bot ignores those:
// the origin channel's own copy is the one to act on, and acting on the relay
// would answer commands for (and double-reply into) a channel it wasn't sent in.
func (m *chatMessageEvent) isForeignSharedChat() bool {
	return m.SourceBroadcasterUserId != nil &&
		*m.SourceBroadcasterUserId != "" &&
		*m.SourceBroadcasterUserId != m.BroadcasterUserId
}

type chatMessageBody struct {
	Text      string     `json:"text"`
	Fragments []fragment `json:"fragments"`
	// example Fragments content:
	// [
	//        {
	//          "type": "text",
	//          "text": "Hi chat",
	//          "cheermote": null,
	//          "emote": null,
	//          "mention": null
	// 	}
	// ]
}

type fragment struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Cheermote *any   `json:"cheermote,omitempty"`
	Emote     *any   `json:"emote,omitempty"`
	Mention   *any   `json:"mention,omitempty"`
}

func (b *Bot) handleWebhookMessage(notification *EventSubSubscriptionResponse) {
	var messageEvent chatMessageEvent
	if err := json.Unmarshal(notification.Event, &messageEvent); err != nil {
		log.Printf("failed to read chat message Event: %s", err.Error())
		return
	}

	// Shared Chat relay from another channel: drop silently before dedupe,
	// counters, and any dispatch or reply (no per-message log -- these are
	// frequent during shared sessions).
	if messageEvent.isForeignSharedChat() {
		return
	}

	if b.seenChatIDs != nil && b.seenChatIDs.seen(messageEvent.MessageId) {
		log.Printf("[EVENTSUB] duplicate chat message_id=%s; dropping", messageEvent.MessageId)
		return
	}

	if messageEvent.ChatterUserId == b.config.botID() || b.isNoReplyLogin(messageEvent.ChatterUserLogin) {
		return
	}

	// Count toward the promo activity gate (bot + no-reply already excluded).
	b.recordChatLine(messageEvent.BroadcasterUserLogin, messageEvent.ChatterUserLogin)
	b.rememberRecentChat(messageEvent.BroadcasterUserLogin, messageEvent.Message.Text)
	b.recordChatActivity(&messageEvent)

	// A paused !stalk doesn't record its target either.
	if b.isStalkTarget(messageEvent.BroadcasterUserLogin, messageEvent.ChatterUserLogin, messageEvent.ChatterUserName) &&
		b.activityEnabled(messageEvent.BroadcasterUserId, activity.Stalk) {
		b.rememberStalkMessage(
			messageEvent.BroadcasterUserLogin,
			messageEvent.ChatterUserLogin,
			messageEvent.ChatterUserName,
			messageEvent.Message.Text,
		)
	}

	msg := strings.ToLower(messageEvent.Message.Text)
	channel := messageEvent.BroadcasterUserLogin
	channelId := messageEvent.BroadcasterUserId
	chatter := messageEvent.ChatterUserLogin

	// !newpromo takes free-form arguments (an interval + a message that may itself
	// contain other command words or URLs). Dispatch it up front and return so the
	// word-by-word scan below never treats the promo body as more commands.
	if strings.HasPrefix(msg, "!newpromo ") {
		if b.commandAllowed(&messageEvent, newPromoTrigger, b.builtinCooldownSecs(newPromoTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			b.handleNewPromoCommand(&messageEvent)
		}
		return
	}

	// !stalk also takes arguments (`set` / `clear` / a username). Dispatch it up
	// front so a target named after another command isn't also fired, and so the
	// no-arg form still works if the DB seed hasn't loaded into b.commands yet.
	if isStalkCommand(msg) {
		if b.triggerEnabled(channelId, stalkTrigger) &&
			b.commandAllowed(&messageEvent, stalkTrigger, b.builtinCooldownSecs(stalkTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			b.handleStalkCommand(&messageEvent)
		}
		return
	}

	// !translate takes a free-form message argument that may itself contain other
	// command triggers. Dispatch it up front and return so that body is never
	// scanned for more commands below.
	if isTranslateCommand(msg) {
		if b.commandAllowed(&messageEvent, translateTrigger, b.builtinCooldownSecs(translateTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			b.handleTranslateCommand(&messageEvent)
		}
		return
	}

	// !quote add takes free-form text that may contain other command triggers.
	// Dispatch it up front, but only once the global !quote seed row has loaded
	// into b.commands: without the row the builtin stays inactive and the
	// message falls through to the normal scan (e.g. a channel's custom !quote).
	if _, enabled := b.lookupCommand(quoteTrigger); enabled && isQuoteCommand(msg) {
		if b.commandAllowed(&messageEvent, quoteTrigger, b.builtinCooldownSecs(quoteTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = quoteTrigger
			b.handleQuoteCommand(&messageEvent)
		}
		return
	}

	// !cmd add|edit|del takes a free-form response that may itself contain
	// other command words. Dispatch it up front and return so the response is
	// never scanned for more commands. Only active once the !cmd seed row is
	// loaded; non-mods are ignored silently (checked before the cooldown gate
	// so they can't burn it).
	if b.cmdActive() && isCmdCommand(msg) {
		if isModOrBroadcaster(&messageEvent) &&
			b.commandAllowed(&messageEvent, cmdTrigger, b.builtinCooldownSecs(cmdTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = cmdTrigger
			b.handleCmdCommand(&messageEvent)
		}
		return
	}

	// !goal <bits> <effect> <title> takes a free-form title that may itself
	// contain other command words. Same shape as !cmd: dispatched up front once
	// its seed row is loaded, mods/broadcaster only ("!goal add" broadcaster
	// only; checked before the cooldown gate, anyone else gets no reply), and
	// return so the title is never scanned for more commands.
	if b.goalActive() && isGoalCommand(msg) {
		if goalRoleAllowed(&messageEvent) && b.triggerEnabled(channelId, goalTrigger) &&
			b.commandAllowed(&messageEvent, goalTrigger, b.builtinCooldownSecs(goalTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = goalTrigger
			b.handleGoalCommand(&messageEvent)
		}
		return
	}

	// !slots takes an optional bet ("!slots 25"). Dispatch it up front, once
	// the global !slots seed row has loaded, and return so whatever follows it
	// is never scanned for more triggers: "!slots !balance" is one usage reply,
	// not two commands. A !slots later in a message still goes through the
	// word scan below as a plain spin, as before.
	if _, enabled := b.lookupCommand(slotsTrigger); enabled && isSlotsCommand(msg) {
		if b.commandAllowed(&messageEvent, slotsTrigger, b.builtinCooldownSecs(slotsTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = slotsTrigger
			b.handleSlotsCommand(&messageEvent)
		}
		return
	}

	// !roulette <amount> <bet> takes arguments. Same shape as !slots:
	// dispatched up front once its seed row has loaded, through the cooldown
	// gate, and return so the arguments are never scanned for more triggers.
	if _, enabled := b.lookupCommand(rouletteTrigger); enabled && isRouletteCommand(msg) {
		if b.commandAllowed(&messageEvent, rouletteTrigger, b.builtinCooldownSecs(rouletteTrigger)) {
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = rouletteTrigger
			b.handleRouletteCommand(&messageEvent)
		}
		return
	}

	// Overlay commands (!b 20, !nuke, ...) run on the streamer's overlay, not
	// here: evaluated by the bot (role, channel switch, cooldown gate), then
	// sent on as one live-only command. A message that isn't one of these makes
	// no relay call: raw chat is never forwarded (chat_activity.go sends counts
	// only). Returns so the arguments are never scanned for more triggers.
	if cmd, ok := b.matchOverlayCommand(&messageEvent); ok {
		b.handleOverlayCommand(&messageEvent, cmd)
		b.maybeAutoShout(channel, channelId, chatter, messageEvent.ChatterUserName)
		return
	}

	// Check for commands. Every builtin and custom dispatch below goes through
	// commandAllowed (cooldown.go) -- keep it that way for new dispatch paths.
	caretChecked := false
	for msgword := range strings.SplitSeq(msg, " ") {
		// Intentional "^" echo: at most one reply per message (only the first
		// word containing "^" is considered), gated by caretEchoAllowed.
		if !caretChecked && strings.Contains(msgword, "^") {
			caretChecked = true
			if b.caretEchoAllowed(&messageEvent) {
				b.say(channelId, "^")
			}
		}
		// A global builtin wins the word; a channel's own custom command with the
		// same trigger falls through to the handling below (a channel can't shadow
		// a builtin in v1).
		if handler, ok := b.lookupCommand(msgword); ok {
			// !goal later in a line (status only, see parseGoalArgs) is still
			// mod-only: role check before the gate so others can't burn it.
			if msgword == goalTrigger && !isModOrBroadcaster(&messageEvent) {
				continue
			}
			// Switched off for this channel on the dashboard. Checked before the
			// gate so a paused command burns no cooldown and isn't counted.
			if !b.triggerEnabled(channelId, msgword) {
				continue
			}
			// Central cooldown gate: silently skip a command still cooling down.
			// !hangman guesses get their own short per-user window (cooldown.go).
			var allowed bool
			if msgword == hangmanTrigger {
				allowed = b.hangmanGateAllowed(&messageEvent)
			} else {
				allowed = b.commandAllowed(&messageEvent, msgword, b.builtinCooldownSecs(msgword))
			}
			if !allowed {
				continue
			}
			log.Printf("[CMD-RECV] [%s] %s: %q", channel, chatter, msg)
			messageEvent.matchedTrigger = msgword
			handler(b, &messageEvent)
			continue
		}
		// Per-channel custom commands (loaded while the channel is live). An
		// ungated global with the same trigger wins — handled above via continue
		// — so a channel can't shadow a builtin in v1.
		if cmd, ok := b.customCommandFor(channel, msgword); ok {
			// Role check first so an unauthorized attempt doesn't burn the
			// cooldown for everyone else.
			if cmd.ResponseTmpl != nil && meetsMinRole(&messageEvent, cmd.MinRole) &&
				b.commandAllowed(&messageEvent, msgword, cmd.CooldownSecs) {
				log.Printf("[CMD-RECV] [%s] %s: %q (custom)", channel, chatter, msg)
				b.replyCustomCommand(&messageEvent, cmd, msgword)
			}
		}
	}

	b.maybeAutoShout(channel, channelId, chatter, messageEvent.ChatterUserName)

}
