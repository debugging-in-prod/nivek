package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// slotsRequestTimeout bounds the spin/balance/refill transaction. The bot
// gives up on its own timeout, but the server side must not hold a row lock
// forever either. For a spin this bound is not tied to the bot's request, and
// it covers only Spin itself, not the overlay emit after it: see
// postSlotsSpinHandler.
const slotsRequestTimeout = 5 * time.Second

// slotsService is the part of slots.NivekSlotsService the endpoints use.
type slotsService interface {
	Spin(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64) (slots.SpinResult, error)
	Balance(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (slots.BalanceResult, error)
	Refill(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin string) (slots.RefillResult, error)
}

// overlayIngester is the part of overlayrelay.Service the spin endpoint uses.
type overlayIngester interface {
	Ingest(in overlayrelay.Incoming) (overlayrelay.Event, bool, error)
	HasActiveDevice(broadcasterTwitchID string) (bool, error)
}

// overlayPusher is the part of *overlayrelay.Registry the spin endpoint uses.
type overlayPusher interface {
	Push(userID int, frame overlayrelay.ServerFrame)
}

// NewPostSlotsSpinEndpoint runs one !slots spin and, for a real spin (win or
// lose), relays it to the broadcaster's overlay as a "slots" event.
//
// relay, registry and ingestLocks must be the same instances the overlay
// EventSub/extension endpoints use (routes/register.go): the registry is where
// live overlays are attached, and the shared per-broadcaster lock keeps live
// frames in seq order across every producer.
func NewPostSlotsSpinEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postSlotsSpinHandler(slots.NewService(nivekSvc), relay, registry, ingestLocks, nivekSvc.Logger())
}

func postSlotsSpinHandler(svc slotsService, relay overlayIngester, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req slots.SpinRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := slots.ValidateSpinRequest(req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		// nil means the channel's default bet (0 to the service). An explicit
		// bet was range-checked above; affordability is checked inside the
		// spin transaction against the locked balance.
		var bet int64
		if req.Bet != nil {
			bet = *req.Bet
		}

		// Spin runs on a context detached from the request. The bot gives up
		// after its own timeout and hangs up; if that cancelled Spin around
		// commit, the debit could land while Spin still returned an error, and
		// the spin's overlay event would never be written. slotsRequestTimeout
		// bounds Spin only. The overlay emit after it (emitSlotsEvent:
		// HasActiveDevice, Ingest, Push) takes no context and is not covered
		// by this deadline.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request().Context()), slotsRequestTimeout)
		defer cancel()

		// The ledger transaction commits inside Spin, before anything touches
		// the overlay log. The overlay is best-effort from here on: the chatter
		// has already paid (or won), so an overlay failure is logged and the
		// result is still returned.
		res, err := svc.Spin(ctx, req.ChannelTwitchID, req.ChatterTwitchID, req.ChatterLogin, req.ChatterDisplayName, bet)
		if err != nil {
			if errors.Is(err, slots.ErrInvalidRequest) {
				return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid bet"})
			}
			logger.Errorf("[Slots] spin %s/%s: %v", req.ChannelTwitchID, req.ChatterTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "spin failed"})
		}

		if res.IsSpin() {
			emitSlotsEvent(relay, registry, ingestLocks, logger, req, res)
		}

		return c.JSON(http.StatusOK, spinResponse(res))
	}
}

// emitSlotsEvent appends the spin to the broadcaster's overlay log and pushes
// it to a live overlay, holding the shared per-broadcaster ingest lock across
// both (same as the EventSub handler). Push never blocks. Errors are logged,
// never returned: the spin is already committed. It takes no context: nothing
// here is tied to the bot's request (see postSlotsSpinHandler).
//
// Only broadcasters with an active overlay device get the event, the same
// gate the overlay EventSub subscriptions use. Without it, every spin in a
// channel with no overlay would leave a row that a later-provisioned overlay
// would replay as a backlog of stale spins. A failed device lookup fails open:
// an unused row is better than dropping a paid spin's event.
//
// It is idempotent per spin: the message id is "slots:<spin_id>", and the
// overlay_event (user_id, twitch_message_id) unique constraint turns a repeat
// into isNew=false, which is not pushed again. The ledger is never touched
// here, so nothing on this path can debit twice.
func emitSlotsEvent(relay overlayIngester, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger, req slots.SpinRequest, res slots.SpinResult) {
	payload, err := json.Marshal(slotsPayload(req, res))
	if err != nil {
		logger.Errorf("[Slots] marshal overlay payload for spin %s: %v", res.SpinID, err)
		return
	}
	relayBotEvent(relay, registry, ingestLocks, logger, "[Slots]", res.SpinID, overlayrelay.Incoming{
		TwitchMessageID:   overlayrelay.SlotsMessageIDPrefix + res.SpinID,
		BroadcasterUserID: req.ChannelTwitchID,
		Kind:              overlayrelay.KindSlots,
		Payload:           payload,
	})
}

// relayBotEvent is the delivery path shared by the bot-produced overlay
// events (!slots and !roulette spins): gate on an active overlay device
// (failing open), then ingest into the durable log and push a new event to a
// live overlay, holding the shared per-broadcaster ingest lock across both.
// Best-effort: every error is logged under tag, never returned.
func relayBotEvent(relay overlayIngester, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger, tag, spinID string, incoming overlayrelay.Incoming) {
	hasDevice, err := relay.HasActiveDevice(incoming.BroadcasterUserID)
	if err != nil {
		logger.Warnf("%s active-device check for spin %s failed, emitting anyway: %v", tag, spinID, err)
	} else if !hasDevice {
		return
	}

	unlock := ingestLocks.Lock(incoming.BroadcasterUserID)
	defer unlock()

	event, isNew, err := relay.Ingest(incoming)
	if err != nil {
		if errors.Is(err, overlayrelay.ErrUnknownBroadcaster) {
			// The channel has no local account: nothing to deliver to.
			logger.Warnf("%s overlay ingest for spin %s: %v", tag, spinID, err)
			return
		}
		logger.Errorf("%s overlay ingest for spin %s: %v", tag, spinID, err)
		return
	}
	if isNew {
		registry.Push(event.UserId, overlayrelay.ServerFrame{
			Type:  overlayrelay.MsgEvent,
			Event: &event,
		})
	}
}

// slotsPayload builds the overlay contract (overlayrelay.SlotsPayload).
func slotsPayload(req slots.SpinRequest, res slots.SpinResult) overlayrelay.SlotsPayload {
	return overlayrelay.SlotsPayload{
		SpinID:     res.SpinID,
		UserID:     req.ChatterTwitchID,
		UserLogin:  req.ChatterLogin,
		UserName:   res.DisplayName,
		Result:     res.Status,
		Symbols:    res.Symbols[:],
		Bet:        res.Bet,
		Payout:     res.Payout,
		NewBalance: res.NewBalance,
		UnitName:   res.UnitName,
		CreatedAt:  res.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func spinResponse(res slots.SpinResult) slots.SpinResponse {
	out := slots.SpinResponse{
		Status:     res.Status,
		Symbols:    []string{},
		Bet:        res.Bet,
		Payout:     res.Payout,
		NewBalance: res.NewBalance,
		UnitName:   res.UnitName,
		SpinID:     res.SpinID,

		DefaultBet:   res.DefaultBet,
		RefillAmount: res.RefillAmount,
	}
	if res.IsSpin() {
		out.Symbols = res.Symbols[:]
	}
	return out
}

// NewPostCurrencyBalanceEndpoint returns a chatter's balance in one channel,
// creating it with the starting grant on first use (hence POST, not GET).
func NewPostCurrencyBalanceEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return postCurrencyBalanceHandler(slots.NewService(nivekSvc), nivekSvc.Logger())
}

func postCurrencyBalanceHandler(svc slotsService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req slots.BalanceRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := slots.ValidateBalanceRequest(req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), slotsRequestTimeout)
		defer cancel()

		res, err := svc.Balance(ctx, req.ChannelTwitchID, req.ChatterTwitchID, req.ChatterLogin)
		if err != nil {
			logger.Errorf("[Slots] balance %s/%s: %v", req.ChannelTwitchID, req.ChatterTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "balance lookup failed"})
		}
		return c.JSON(http.StatusOK, slots.BalanceResponse{Balance: res.Balance, UnitName: res.UnitName})
	}
}

// NewPostSlotsRefillEndpoint runs one !refill: it credits slots.DefaultRefill
// only when the chatter's balance in the channel is exactly 0, inside one
// row-locked transaction, so concurrent refills credit at most once.
func NewPostSlotsRefillEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return postSlotsRefillHandler(slots.NewService(nivekSvc), nivekSvc.Logger())
}

func postSlotsRefillHandler(svc slotsService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req slots.RefillRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		if err := slots.ValidateRefillRequest(req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		// Tied to the request, like balance: if the bot hangs up, the
		// transaction either commits (the chatter has 100, and the bot stays
		// silent) or rolls back (nothing changed). Both are consistent.
		ctx, cancel := context.WithTimeout(c.Request().Context(), slotsRequestTimeout)
		defer cancel()

		res, err := svc.Refill(ctx, req.ChannelTwitchID, req.ChatterTwitchID, req.ChatterLogin)
		if err != nil {
			logger.Errorf("[Slots] refill %s/%s: %v", req.ChannelTwitchID, req.ChatterTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "refill failed"})
		}
		return c.JSON(http.StatusOK, slots.RefillResponse{
			Status:   res.Status,
			Balance:  res.Balance,
			Amount:   res.Amount,
			UnitName: res.UnitName,
		})
	}
}

// leaderboardService is the part of slots.NivekSlotsService the !top endpoint
// uses.
type leaderboardService interface {
	Leaderboard(ctx context.Context, channelTwitchID string) (slots.LeaderboardResult, error)
}

// NewGetCurrencyTopEndpoint returns a channel's top balances for !top
// (?channel_twitch_id=...). Read-only: it never creates balance rows.
func NewGetCurrencyTopEndpoint(nivekSvc nivek.NivekService) echo.HandlerFunc {
	return getCurrencyTopHandler(slots.NewService(nivekSvc), nivekSvc.Logger())
}

func getCurrencyTopHandler(svc leaderboardService, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		channelID := c.QueryParam("channel_twitch_id")
		if err := slots.ValidateChannelID(channelID); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), slotsRequestTimeout)
		defer cancel()

		res, err := svc.Leaderboard(ctx, channelID)
		if err != nil {
			logger.Errorf("[Slots] leaderboard %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "leaderboard lookup failed"})
		}
		entries := res.Entries
		if entries == nil {
			entries = []slots.LeaderboardEntry{}
		}
		return c.JSON(http.StatusOK, slots.LeaderboardResponse{Entries: entries, UnitName: res.UnitName})
	}
}
