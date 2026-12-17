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

// rouletteService is the part of slots.NivekRouletteService the endpoint uses.
type rouletteService interface {
	SpinRoulette(ctx context.Context, channelTwitchID, chatterTwitchID, chatterLogin, chatterDisplayName string, bet int64, sel slots.RouletteBet) (slots.RouletteResult, error)
}

// NewPostRouletteSpinEndpoint runs one !roulette spin and, for a real spin
// (win or loss), relays it to the broadcaster's overlay as a "roulette" event.
//
// relay, registry and ingestLocks must be the same instances the overlay
// EventSub/extension and !slots endpoints use (routes/register.go).
func NewPostRouletteSpinEndpoint(nivekSvc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	return postRouletteSpinHandler(slots.NewRouletteService(nivekSvc), relay, registry, ingestLocks, nivekSvc.Logger())
}

func postRouletteSpinHandler(svc rouletteService, relay overlayIngester, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req slots.RouletteSpinRequest
		if err := c.Bind(&req); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "decode body"})
		}
		sel, err := slots.ValidateRouletteSpinRequest(req)
		if err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}

		// Same as !slots: the spin runs on a context detached from the
		// request, so a bot that gives up and hangs up can't cancel it around
		// commit (debit landed, error returned, no overlay event). The bot
		// never retries a spin. slotsRequestTimeout bounds the spin only, not
		// the overlay emit after it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request().Context()), slotsRequestTimeout)
		defer cancel()

		res, err := svc.SpinRoulette(ctx, req.ChannelTwitchID, req.ChatterTwitchID, req.ChatterLogin, req.ChatterDisplayName, req.Bet, sel)
		if err != nil {
			if errors.Is(err, slots.ErrInvalidRequest) {
				return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid bet"})
			}
			logger.Errorf("[Roulette] spin %s/%s: %v", req.ChannelTwitchID, req.ChatterTwitchID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "spin failed"})
		}

		// The ledger has committed; the overlay is best-effort from here.
		if res.IsSpin() {
			emitRouletteEvent(relay, registry, ingestLocks, logger, req, res)
		}

		return c.JSON(http.StatusOK, rouletteResponse(res))
	}
}

// emitRouletteEvent relays a committed roulette spin to the broadcaster's
// overlay through the same path as !slots (relayBotEvent): only with an
// active overlay device (fail open), under the shared ingest lock, and
// idempotent per spin via the "roulette:<spin_id>" message id. Errors are
// logged, never returned; nothing here touches the ledger.
func emitRouletteEvent(relay overlayIngester, registry overlayPusher, ingestLocks *overlayrelay.KeyedMutex, logger logrus.FieldLogger, req slots.RouletteSpinRequest, res slots.RouletteResult) {
	payload, err := json.Marshal(roulettePayload(res))
	if err != nil {
		logger.Errorf("[Roulette] marshal overlay payload for spin %s: %v", res.SpinID, err)
		return
	}
	relayBotEvent(relay, registry, ingestLocks, logger, "[Roulette]", res.SpinID, overlayrelay.Incoming{
		TwitchMessageID:   overlayrelay.RouletteMessageIDPrefix + res.SpinID,
		BroadcasterUserID: req.ChannelTwitchID,
		Kind:              overlayrelay.KindRoulette,
		Payload:           payload,
	})
}

// roulettePayload builds the overlay contract (overlayrelay.RoulettePayload).
func roulettePayload(res slots.RouletteResult) overlayrelay.RoulettePayload {
	return overlayrelay.RoulettePayload{
		SpinID:     res.SpinID,
		User:       res.DisplayName,
		BetType:    res.Selection.Type,
		BetValue:   res.Selection.Value(),
		Pocket:     res.Pocket,
		Color:      res.Color,
		Result:     res.Status,
		Bet:        res.Bet,
		Payout:     res.Payout,
		NewBalance: res.NewBalance,
		UnitName:   res.UnitName,
		CreatedAt:  res.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func rouletteResponse(res slots.RouletteResult) slots.RouletteSpinResponse {
	out := slots.RouletteSpinResponse{
		Status:       res.Status,
		SpinID:       res.SpinID,
		BetType:      res.Selection.Type,
		BetValue:     res.Selection.Value(),
		Bet:          res.Bet,
		Payout:       res.Payout,
		NewBalance:   res.NewBalance,
		UnitName:     res.UnitName,
		RefillAmount: res.RefillAmount,
	}
	if res.IsSpin() {
		out.Pocket = res.Pocket
		out.Color = res.Color
	}
	return out
}
