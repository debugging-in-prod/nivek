package twitchbot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

const (
	slotsTrigger   = "!slots"
	balanceTrigger = "!balance"
)

// slotsAPITimeout bounds the core-api call on the message path.
var slotsAPITimeout = 5 * time.Second

// handleSlotsCommand implements !slots: one spin of the channel's slot
// machine. core-api decides the outcome, moves the currency and relays the
// spin to the broadcaster's overlay; the bot only reports a win.
//
// Chat output is deliberately minimal so the machine can't become a spam
// vector: a loss, insufficient funds, a disabled machine and any error are all
// silent (the overlay animation is the feedback for a loss). Only a win gets
// one short line. Dispatch, and therefore the central cooldown gate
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

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.SlotsSpin(ctx, slots.SpinRequest{
		ChannelTwitchID:    message.BroadcasterUserId,
		ChannelLogin:       message.BroadcasterUserLogin,
		ChatterTwitchID:    message.ChatterUserId,
		ChatterLogin:       message.ChatterUserLogin,
		ChatterDisplayName: message.ChatterUserName,
	})
	if err != nil {
		log.Printf("[SLOTS] [%s] spin for %s failed: %v", message.BroadcasterUserLogin, message.ChatterUserLogin, err)
		return
	}
	log.Printf("[SLOTS] [%s] %s: %s (balance %d)", message.BroadcasterUserLogin, message.ChatterUserLogin, res.Status, res.NewBalance)

	if res.Status != slots.StatusWin {
		return
	}
	b.say(message.BroadcasterUserId, fmt.Sprintf("@%s hit the jackpot! +%d %s (balance: %d)",
		chatterDisplay(message), res.Payout, res.UnitName, res.NewBalance))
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
