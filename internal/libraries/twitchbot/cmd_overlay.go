package twitchbot

import (
	"context"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// overlayCommandTimeout bounds the core-api call on the message path. It is
// short because core-api only does an in-memory push, and a late command is
// worth nothing.
const overlayCommandTimeout = 2 * time.Second

// overlayCommand is a chat command the streamer's overlay performs. The bot
// decides whether it runs, then sends it to the overlay through core-api. It
// never replies in chat.
type overlayCommand struct {
	// trigger is the canonical "!" trigger. Aliases share it, so they share one
	// cooldown and reach the overlay under one name.
	trigger string
	// minRole is a command.min_role value (see meetsMinRole).
	minRole string
	// maxArgs is how many words after the trigger the overlay uses. Any others
	// are dropped here, so stray chat text is not forwarded.
	maxArgs int
}

// name is the command's name on the wire: the trigger without its "!".
func (c overlayCommand) name() string { return strings.TrimPrefix(c.trigger, "!") }

// overlayCommands is every recognised overlay command, keyed by lowercase
// trigger (aliases included). It is code and not nivek.command rows because a
// global row would claim its trigger in every channel; these give way to a
// channel's own custom command (see matchOverlayCommand).
//
// docs/OVERLAY_RELAY.md lists the names: they are a contract with the overlay.
var overlayCommands = buildOverlayCommands()

func buildOverlayCommands() map[string]overlayCommand {
	out := map[string]overlayCommand{}
	add := func(maxArgs int, trigger string, aliases ...string) {
		cmd := overlayCommand{trigger: trigger, minRole: "everyone", maxArgs: maxArgs}
		for _, t := range append(aliases, trigger) {
			out[t] = cmd
		}
	}

	// Physics scene.
	add(1, "!b")                                                  // count or preset
	add(1, "!g", "!grenade", "!grenades", "!granade", "!grandma") // count
	add(1, "!laser")                                              // angle
	add(1, "!zerog", "!0g")                                       // seconds
	add(0, "!n")
	add(0, "!nuke")
	add(0, "!shake")
	add(0, "!snow")

	// Sounds.
	for _, t := range []string{"!beginning", "!d", "!fart", "!knock", "!quack", "!twist_it", "!yippee"} {
		add(0, t)
	}

	// Stream info and known users.
	for _, t := range []string{"!add_me", "!discord", "!whostream"} {
		add(0, t)
	}

	// Channel extras: the overlay ignores these unless its own setting is on.
	for _, t := range []string{"!c_source", "!irad", "!mika", "!pandano", "!scawy", "!toggle_music"} {
		add(0, t)
	}
	return out
}

// matchOverlayCommand finds the overlay command a message starts with. Only
// the first word counts: "!nuke" later in a sentence is ordinary chat. A
// global builtin or the channel's own custom command with the same trigger
// wins, so an overlay command never takes over a trigger a streamer already
// uses.
func (b *Bot) matchOverlayCommand(message *chatMessageEvent) (overlayCommand, bool) {
	trigger, _, _ := strings.Cut(strings.ToLower(message.Message.Text), " ")
	cmd, ok := overlayCommands[trigger]
	if !ok {
		return overlayCommand{}, false
	}
	if _, taken := b.lookupCommand(trigger); taken {
		return overlayCommand{}, false
	}
	if _, taken := b.customCommandFor(message.BroadcasterUserLogin, trigger); taken {
		return overlayCommand{}, false
	}
	return cmd, true
}

// evaluateOverlayCommand decides whether cmd may run for this message, and
// returns its arguments. The order matters: role, channel switch and argument
// checks come before the cooldown gate, so a refused use burns no cooldown and
// isn't counted as usage.
func (b *Bot) evaluateOverlayCommand(message *chatMessageEvent, cmd overlayCommand) (args []string, allowed bool) {
	if !meetsMinRole(message, cmd.minRole) || !b.triggerEnabled(message.BroadcasterUserId, cmd.trigger) {
		return nil, false
	}
	args = overlayCommandArgs(message.Message.Text, cmd.maxArgs)
	for _, arg := range args {
		if utf8.RuneCountInString(arg) > overlayrelay.MaxCommandArgLen {
			return nil, false
		}
	}
	// 0 = the central default windows; there is no command row to read one from.
	return args, b.commandAllowed(message, cmd.trigger, 0)
}

// overlayCommandArgs returns up to maxArgs words after the trigger, in their
// original case.
func overlayCommandArgs(text string, maxArgs int) []string {
	_, rest, _ := strings.Cut(text, " ")
	args := strings.Fields(stripInvisible(rest))
	return args[:min(len(args), maxArgs)]
}

// handleOverlayCommand evaluates cmd and, if it may run, sends it to the
// channel's overlay. It is silent in chat whatever happens. A failed call is
// logged and never retried: a timeout doesn't mean the overlay missed it, and
// a repeat would play the effect twice.
func (b *Bot) handleOverlayCommand(message *chatMessageEvent, cmd overlayCommand) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" || message.ChatterUserId == "" {
		return
	}
	args, allowed := b.evaluateOverlayCommand(message, cmd)
	if !allowed {
		return
	}
	log.Printf("[CMD-RECV] [%s] %s: %s %q (overlay)", message.BroadcasterUserLogin, message.ChatterUserLogin, cmd.trigger, args)

	isBroadcaster := message.BroadcasterUserId == message.ChatterUserId
	ctx, cancel := context.WithTimeout(context.Background(), overlayCommandTimeout)
	defer cancel()
	if _, err := b.coreAPI.PushOverlayCommand(ctx, overlayrelay.CommandRequest{
		ChannelTwitchID: message.BroadcasterUserId,
		Command:         cmd.name(),
		Args:            args,
		UserID:          message.ChatterUserId,
		UserLogin:       message.ChatterUserLogin,
		UserName:        chatterDisplay(message),
		UserColor:       message.Color,
		IsMod:           !isBroadcaster && isModOrBroadcaster(message),
		IsBroadcaster:   isBroadcaster,
	}); err != nil {
		log.Printf("[OVERLAY] [%s] %s from %s not sent: %v", message.BroadcasterUserLogin, cmd.trigger, message.ChatterUserLogin, err)
	}
}
