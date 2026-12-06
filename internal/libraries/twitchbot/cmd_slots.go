package twitchbot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

const (
	slotsTrigger   = "!slots"
	balanceTrigger = "!balance"
	refillTrigger  = "!refill"
)

// slotsAPITimeout bounds the core-api call on the message path.
var slotsAPITimeout = 5 * time.Second

// isSlotsCommand reports whether a lowercased message starts with !slots (bare
// or with arguments). Such messages are dispatched up front so their arguments
// are never scanned for more triggers.
func isSlotsCommand(msg string) bool {
	return msg == slotsTrigger || strings.HasPrefix(msg, slotsTrigger+" ")
}

// parseSlotsBet reads the optional bet from a !slots message. Only a message
// that starts with !slots has arguments; a !slots matched mid-message by the
// word scan is a plain spin, as before. It returns (nil, true) for a plain
// spin (the channel's default bet), (&n, true) for "!slots <n>" with
// 1 <= n <= slots.MaxAmount, and ok=false for anything else: a non-number,
// 0, a negative, an overflow-sized number, or extra words.
func parseSlotsBet(text string) (bet *int64, ok bool) {
	raw := strings.TrimSpace(text)
	if !isSlotsCommand(strings.ToLower(raw)) {
		return nil, true
	}
	fields := strings.Fields(stripInvisible(raw[len(slotsTrigger):]))
	switch len(fields) {
	case 0:
		return nil, true
	case 1:
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || n < 1 || n > slots.MaxAmount {
			return nil, false
		}
		return &n, true
	default:
		return nil, false
	}
}

// handleSlotsCommand implements !slots and !slots <amount>: one spin of the
// channel's slot machine. core-api decides the outcome, checks the bet
// against the balance, moves the currency and relays the spin to the
// broadcaster's overlay.
//
// Chat output stays minimal so the machine can't become a spam vector: at
// most one line per invocation. A win gets one line; a spin that could not
// run because the chatter can't afford it gets one line that says why; bad
// input gets a usage line and never reaches core-api (so it cannot debit). A
// loss, a disabled machine and any error are silent (the overlay animation is
// the feedback for a loss). Dispatch, and therefore the central cooldown gate
// (commandAllowed, 5s global / 15s per user by default), happens in
// handleWebhookMessage before this runs.
//
// Never retry a spin. A timeout does not mean the spin failed: core-api
// finishes it (debit and overlay event) even after the bot hangs up, so a
// retry would debit twice. A timed-out spin stays silent, and its late result
// is never read.
func (b *Bot) handleSlotsCommand(message *chatMessageEvent) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" || message.ChatterUserId == "" {
		return
	}

	bet, ok := parseSlotsBet(message.Message.Text)
	if !ok {
		b.say(message.BroadcasterUserId, fmt.Sprintf("@%s usage: !slots or !slots <amount>", chatterDisplay(message)))
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.SlotsSpin(ctx, slots.SpinRequest{
		ChannelTwitchID:    message.BroadcasterUserId,
		ChannelLogin:       message.BroadcasterUserLogin,
		ChatterTwitchID:    message.ChatterUserId,
		ChatterLogin:       message.ChatterUserLogin,
		ChatterDisplayName: message.ChatterUserName,
		Bet:                bet,
	})
	if err != nil {
		log.Printf("[SLOTS] [%s] spin for %s failed: %v", message.BroadcasterUserLogin, message.ChatterUserLogin, err)
		return
	}
	log.Printf("[SLOTS] [%s] %s: %s (bet %d, balance %d)", message.BroadcasterUserLogin, message.ChatterUserLogin, res.Status, res.Bet, res.NewBalance)

	if reply := slotsReply(chatterDisplay(message), bet != nil, res); reply != "" {
		b.say(message.BroadcasterUserId, reply)
	}
}

// slotsReply is the one chat line for a spin result, or "" for silence.
// customBet is whether the chatter typed an amount. The amounts and unit come
// from core-api (the channel's settings); the fallbacks only cover an older
// core-api that doesn't send them.
func slotsReply(name string, customBet bool, res slots.SpinResponse) string {
	unit := orDefault(res.UnitName, slots.DefaultUnitName)
	switch res.Status {
	case slots.StatusWin:
		return fmt.Sprintf("@%s hit the jackpot! +%d %s (balance: %d)", name, res.Payout, unit, res.NewBalance)
	case slots.StatusInsufficientFunds:
		switch {
		case res.NewBalance <= 0:
			defaultBet := res.DefaultBet
			if defaultBet <= 0 {
				defaultBet = slots.DefaultBet
			}
			refill := res.RefillAmount
			if refill <= 0 {
				refill = slots.DefaultRefill
			}
			return fmt.Sprintf("@%s you're out of %s! Slots costs %d %s. Type !refill to get %d more.",
				name, unit, defaultBet, unit, refill)
		case customBet:
			return fmt.Sprintf("@%s you only have %d %s.", name, res.NewBalance, unit)
		default:
			return fmt.Sprintf("@%s you only have %d %s. Type !slots %d to bet them all.",
				name, res.NewBalance, unit, res.NewBalance)
		}
	}
	// Loss, disabled, or a status this binary doesn't know: silent.
	return ""
}

// handleRefillCommand implements !refill: when the chatter has exactly 0 of
// the channel's currency, core-api credits the refill amount (atomically, so
// concurrent refills credit once). Otherwise nothing is credited and the reply
// says why. A disabled machine and any error are silent. Cooldown comes from
// the command row. Like a spin, a refill is never retried.
func (b *Bot) handleRefillCommand(message *chatMessageEvent) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" || message.ChatterUserId == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.SlotsRefill(ctx, slots.RefillRequest{
		ChannelTwitchID: message.BroadcasterUserId,
		ChatterTwitchID: message.ChatterUserId,
		ChatterLogin:    message.ChatterUserLogin,
	})
	if err != nil {
		log.Printf("[SLOTS] [%s] refill for %s failed: %v", message.BroadcasterUserLogin, message.ChatterUserLogin, err)
		return
	}
	log.Printf("[SLOTS] [%s] %s: refill %s (balance %d)", message.BroadcasterUserLogin, message.ChatterUserLogin, res.Status, res.Balance)

	name := chatterDisplay(message)
	unit := orDefault(res.UnitName, slots.DefaultUnitName)
	switch res.Status {
	case slots.StatusRefilled:
		b.say(message.BroadcasterUserId, fmt.Sprintf("@%s you got %d %s. Balance: %d", name, res.Amount, unit, res.Balance))
	case slots.StatusNotEmpty:
		b.say(message.BroadcasterUserId, fmt.Sprintf("@%s !refill only works when you have 0 %s. You have %d.", name, unit, res.Balance))
	}
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// handleBalanceCommand implements !balance: one line with the chatter's
// balance in this channel (created with the starting grant on first use).
// Errors are logged and silent. Cooldown comes from the command row.
func (b *Bot) handleBalanceCommand(message *chatMessageEvent) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" || message.ChatterUserId == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.CurrencyBalance(ctx, slots.BalanceRequest{
		ChannelTwitchID: message.BroadcasterUserId,
		ChatterTwitchID: message.ChatterUserId,
		ChatterLogin:    message.ChatterUserLogin,
	})
	if err != nil {
		log.Printf("[SLOTS] [%s] balance for %s failed: %v", message.BroadcasterUserLogin, message.ChatterUserLogin, err)
		return
	}
	b.say(message.BroadcasterUserId, fmt.Sprintf("@%s you have %d %s",
		chatterDisplay(message), res.Balance, res.UnitName))
}

// chatterDisplay is the chatter's display name, falling back to the login.
func chatterDisplay(message *chatMessageEvent) string {
	if name := strings.TrimSpace(message.ChatterUserName); name != "" {
		return name
	}
	return message.ChatterUserLogin
}
