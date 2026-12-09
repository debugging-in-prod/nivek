package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

// redemptionCreditTimeout bounds the credit transaction. Twitch expects a
// response within a few seconds and retries on a timeout anyway, so holding a
// balance row lock longer than this buys nothing.
const redemptionCreditTimeout = 3 * time.Second

// redemptionCreditor is the part of slots.NivekChannelPointsService the
// webhook uses.
type redemptionCreditor interface {
	CreditRedemption(ctx context.Context, r slots.RedemptionCredit) (slots.RedemptionCreditResult, error)
}

// creditRedemption credits nivek coins for an already ingested channel-point
// redemption and returns the HTTP status for Twitch.
//
// Only a transient store failure returns 500, so Twitch redelivers and the
// credit is retried (the per-redemption key makes that safe). Everything else
// is acknowledged with 204: the feature being off, another reward, a canceled
// or malformed redemption, a reward cheaper than one coin, a replay, the
// migration not applied yet, and any bug (a panic here is recovered and
// logged). Repeated error responses count toward Twitch disabling the
// subscription, and that subscription also feeds the overlay, so nothing that
// a retry cannot fix may answer 5xx.
//
// The bot is not involved and nothing is posted to chat; viewers see the
// coins through !balance.
func creditRedemption(ctx context.Context, logger logrus.FieldLogger, credits redemptionCreditor, incoming overlayrelay.Incoming) (status int) {
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf("[ChannelPoints] credit panic for broadcaster %s message %s: %v", incoming.BroadcasterUserID, incoming.TwitchMessageID, r)
			status = http.StatusNoContent
		}
	}()

	if credits == nil {
		return http.StatusNoContent
	}

	var p overlayrelay.RedemptionPayload
	if err := json.Unmarshal(incoming.Payload, &p); err != nil {
		// The payload was produced by ParseNotification moments ago, so this
		// is a bug, not something a retry fixes.
		logger.Errorf("[ChannelPoints] decode redemption payload for broadcaster %s: %v", incoming.BroadcasterUserID, err)
		return http.StatusNoContent
	}

	ctx, cancel := context.WithTimeout(ctx, redemptionCreditTimeout)
	defer cancel()

	res, err := credits.CreditRedemption(ctx, slots.RedemptionCredit{
		ChannelTwitchID: incoming.BroadcasterUserID,
		ChatterTwitchID: p.UserID,
		ChatterLogin:    p.UserLogin,
		RedemptionID:    p.RedemptionID,
		RewardID:        p.RewardID,
		RewardCost:      int64(p.RewardCost),
		Status:          p.Status,
	})
	if err != nil {
		if errors.Is(err, slots.ErrSchemaNotMigrated) {
			// database/prod-apply-channel-points-coins.sql has not been
			// applied, so no channel can have opted in yet: acknowledge.
			logger.Warnf("[ChannelPoints] channel points columns missing (apply database/prod-apply-channel-points-coins.sql): %v", err)
			return http.StatusNoContent
		}
		logger.Errorf("[ChannelPoints] credit redemption %s for broadcaster %s: %v", p.RedemptionID, incoming.BroadcasterUserID, err)
		return http.StatusInternalServerError
	}

	switch res.Status {
	case slots.StatusRedemptionCredited:
		logger.Infof("[ChannelPoints] credited %d %s to %s (%s) in %s for redemption %s (cost %d)",
			res.Coins, res.UnitName, p.UserLogin, p.UserID, incoming.BroadcasterUserID, p.RedemptionID, p.RewardCost)
		if res.Remainder != 0 {
			// Once per redemption: a replay is already_credited and skips this.
			logger.Warnf("[ChannelPoints] reward %s in %s costs %d, not a multiple of %d points per coin; %d points of redemption %s bought nothing",
				p.RewardID, incoming.BroadcasterUserID, p.RewardCost, res.PointsPerCoin, res.Remainder, p.RedemptionID)
		}
	case slots.StatusRedemptionBelowRate:
		logger.Warnf("[ChannelPoints] reward %s in %s costs %d, below %d points per coin; redemption %s credited nothing",
			p.RewardID, incoming.BroadcasterUserID, p.RewardCost, res.PointsPerCoin, p.RedemptionID)
	case slots.StatusRedemptionAlreadyCredited:
		logger.Debugf("[ChannelPoints] redemption %s in %s already credited", p.RedemptionID, incoming.BroadcasterUserID)
	}
	return http.StatusNoContent
}
