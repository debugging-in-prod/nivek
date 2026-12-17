package twitchbot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

const rouletteTrigger = "!roulette"

// rouletteUsage is the single reply to a !roulette the bot can't parse.
const rouletteUsage = "usage: !roulette <amount> <red|black|even|odd|0-36>"

// isRouletteCommand reports whether a lowercased message starts with
// !roulette (bare or with arguments). Such messages are dispatched up front so
// their arguments are never scanned for more triggers.
func isRouletteCommand(msg string) bool {
	return msg == rouletteTrigger || strings.HasPrefix(msg, rouletteTrigger+" ")
}

// parseRouletteArgs reads "!roulette <amount> <bet>" from a chat message.
//
// <amount> is plain decimal digits, 1..slots.MaxAmount. <bet> is red, black,
// even or odd (any case) or a number 0..36 (a straight bet). The reverse order
// "!roulette <bet> <amount>" is accepted too, but only when the first reading
// is invalid: with two numbers the first is always the amount, so
// "!roulette 100 17" bets 100 on 17, while "!roulette 17 100" (100 is not a
// pocket) bets 100 on 17 as well. Anything else (no arguments, one or three+
// arguments, a message where !roulette is not the first word) is ok=false.
func parseRouletteArgs(text string) (amount int64, sel slots.RouletteBet, ok bool) {
	raw := strings.TrimSpace(text)
	if !isRouletteCommand(strings.ToLower(raw)) {
		return 0, slots.RouletteBet{}, false
	}
	fields := strings.Fields(stripInvisible(raw[len(rouletteTrigger):]))
	if len(fields) != 2 {
		return 0, slots.RouletteBet{}, false
	}
	if amount, ok := parseRouletteAmount(fields[0]); ok {
		if sel, ok := slots.ParseRouletteSelection(fields[1]); ok {
			return amount, sel, true
		}
	}
	if sel, ok := slots.ParseRouletteSelection(fields[0]); ok {
		if amount, ok := parseRouletteAmount(fields[1]); ok {
			return amount, sel, true
		}
	}
	return 0, slots.RouletteBet{}, false
}

// parseRouletteAmount accepts plain decimal digits with a value
// 1..slots.MaxAmount (no sign, no spaces).
func parseRouletteAmount(s string) (int64, bool) {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > slots.MaxAmount {
		return 0, false
	}
	return n, true
}

// handleRouletteCommand implements !roulette <amount> <bet>: one bet on one
// spin of a single-zero wheel. core-api picks the pocket, checks the bet
// against the balance, moves the currency and relays the spin to the
// broadcaster's overlay.
//
// Chat output matches !slots: at most one line per invocation. A win gets one
// line; a spin that could not run because the chatter can't afford it gets one
// line that says why; bad input gets a usage line and never reaches core-api
// (so it cannot debit). A loss, a disabled channel and any error are silent
// (the overlay wheel is the feedback for a loss). Dispatch, and therefore the
// central cooldown gate (commandAllowed), happens in handleWebhookMessage
// before this runs.
//
// Never retry a spin: a timeout does not mean the spin failed (core-api
// finishes it even after the bot hangs up), so a retry could debit twice. A
// timed-out spin stays silent.
func (b *Bot) handleRouletteCommand(message *chatMessageEvent) {
	if b.coreAPI == nil || message.BroadcasterUserId == "" || message.ChatterUserId == "" {
		return
	}

	name := chatterDisplay(message)
	amount, sel, ok := parseRouletteArgs(message.Message.Text)
	if !ok {
		b.say(message.BroadcasterUserId, fmt.Sprintf("@%s %s", name, rouletteUsage))
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slotsAPITimeout)
	defer cancel()
	res, err := b.coreAPI.RouletteSpin(ctx, slots.RouletteSpinRequest{
		ChannelTwitchID:    message.BroadcasterUserId,
		ChannelLogin:       message.BroadcasterUserLogin,
		ChatterTwitchID:    message.ChatterUserId,
		ChatterLogin:       message.ChatterUserLogin,
		ChatterDisplayName: message.ChatterUserName,
		Bet:                amount,
		BetType:            sel.Type,
		BetValue:           sel.Value(),
	})
	if err != nil {
		log.Printf("[ROULETTE] [%s] spin for %s failed: %v", message.BroadcasterUserLogin, message.ChatterUserLogin, err)
		return
	}
	log.Printf("[ROULETTE] [%s] %s: %s (bet %d on %s, pocket %d, balance %d)",
		message.BroadcasterUserLogin, message.ChatterUserLogin, res.Status, res.Bet, res.BetValue, res.Pocket, res.NewBalance)

	if reply := rouletteReply(name, res); reply != "" {
		b.say(message.BroadcasterUserId, reply)
	}
}

// rouletteReply is the one chat line for a spin result, or "" for silence. It
// follows slotsReply: a win shows "+<payout>", the gross amount credited
// (stake back plus winnings, so +200 on a 100 even-money bet), not net profit;
// a loss is silent. A roulette bet is always an explicit amount, so a short
// balance gets slots' custom-bet line, and an empty balance gets slots' refill
// hint without its "Slots costs N" clause (roulette has no fixed cost).
func rouletteReply(name string, res slots.RouletteSpinResponse) string {
	unit := orDefault(res.UnitName, slots.DefaultUnitName)
	switch res.Status {
	case slots.RouletteResultWin:
		return fmt.Sprintf("@%s hit %d %s! +%d %s paid out (balance: %d)",
			name, res.Pocket, res.Color, res.Payout, unit, res.NewBalance)
	case slots.StatusInsufficientFunds:
		if res.NewBalance <= 0 {
			refill := res.RefillAmount
			if refill <= 0 {
				refill = slots.DefaultRefill
			}
			return fmt.Sprintf("@%s you're out of %s! Type !refill to get %d more.", name, unit, refill)
		}
		return fmt.Sprintf("@%s you only have %d %s.", name, res.NewBalance, unit)
	}
	// Loss, disabled, or a status this binary doesn't know: silent.
	return ""
}
