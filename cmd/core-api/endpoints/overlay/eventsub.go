package overlay

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchsig"
)

// maxWebhookBody bounds what we buffer before verifying. EventSub notifications
// are a few kilobytes; anything near this is not one.
const maxWebhookBody = 256 << 10

// NewEventSubEndpoint receives Twitch EventSub notifications for the overlay
// relay.
//
// This is a second, independent callback: the bot already owns /eventsub with
// its own secret and subscription set, and nothing here touches it. Keeping
// them separate means the relay's subscriptions can be created, revoked, and
// have their secret rotated without disturbing chat.
//
// The route is public by necessity -- Twitch authenticates by signing the
// message, not by carrying a session -- so it must stay outside both the JWT
// middleware and the credentialed CORS policy.
//
// ingestLocks serialises append+push per broadcaster so live frames reach the
// outbox in seq order. It must be the same instance every other producer for
// the same broadcasters uses (the extension and !slots endpoints), or two
// producers could push seq N+1 before seq N; routes/register.go builds one and
// hands it to all of them.
//
// After a channel-point redemption is ingested and pushed, the same request
// credits nivek coins for it when the broadcaster opted in (creditRedemption;
// the rule lives in the slots package, channel_points.go). The overlay
// forwarding is unaffected either way. A broadcaster who opted in but has no
// overlay device still gets redemptions here (their redemption subscription
// is kept for channel points alone); those skip the overlay log and are only
// credited.
//
// enabled is the shared tracker the connect endpoint reports. A
// webhook_callback_verification nivek answers, and any notification, mark the
// subscription's type enabled for its broadcaster (a create Twitch accepted is
// only verification-pending until then); a revocation clears it. Each change
// reaches the broadcaster's connected overlay as a "subscriptions" frame
// through the tracker's OnChange hook.
func NewEventSubEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex, enabled *overlayrelay.EnabledSubscriptions) echo.HandlerFunc {
	secret := func() (string, bool) {
		cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig)
		return cfg.OverlayEventSubSecret, ok
	}
	return eventSubHandler(secret, svc.Logger(), relay, registry, ingestLocks, slots.NewChannelPointsService(svc), enabled)
}

// eventSubIngester is the part of overlayrelay.Service the webhook and the
// extension endpoint use.
type eventSubIngester interface {
	Ingest(in overlayrelay.Incoming) (overlayrelay.Event, bool, error)
	IngestWith(in overlayrelay.Incoming, effect overlayrelay.Effect) (overlayrelay.IngestResult, error)
	HasActiveDevice(broadcasterTwitchID string) (bool, error)
}

// eventSubPusher is the part of *overlayrelay.Registry the webhook uses.
type eventSubPusher interface {
	Push(userID int, frame overlayrelay.ServerFrame)
}

// eventSubHandler is NewEventSubEndpoint with its dependencies injected, so
// tests can drive it without a database. secret returns the configured
// OVERLAY_EVENTSUB_SECRET; ok is false when the config is not core-api's.
func eventSubHandler(secret func() (string, bool), logger logrus.FieldLogger, relay eventSubIngester, registry eventSubPusher, ingestLocks *overlayrelay.KeyedMutex, credits redemptionCreditor, enabled *overlayrelay.EnabledSubscriptions) echo.HandlerFunc {
	return func(c echo.Context) error {
		eventSubSecret, ok := secret()
		if !ok {
			return c.NoContent(http.StatusInternalServerError)
		}
		if eventSubSecret == "" {
			logger.Warn("overlay eventsub called but OVERLAY_EVENTSUB_SECRET is unset")
			return c.NoContent(http.StatusServiceUnavailable)
		}

		// The signature covers the exact bytes received, so the body must be
		// read raw and verified before anything parses or re-marshals it.
		raw, err := io.ReadAll(io.LimitReader(c.Request().Body, maxWebhookBody))
		if err != nil {
			return c.NoContent(http.StatusBadRequest)
		}

		header := c.Request().Header
		if !twitchsig.Verify(header, raw, eventSubSecret) {
			// Deliberately terse: a caller who cannot sign gets no detail about
			// why, and this is the one route an unauthenticated internet can
			// reach.
			return c.NoContent(http.StatusForbidden)
		}
		if overlayrelay.IsStale(header, time.Now().UTC(), overlayrelay.MaxMessageAge) {
			return c.NoContent(http.StatusForbidden)
		}

		switch header.Get(overlayrelay.HeaderMessageType) {
		case overlayrelay.MessageTypeVerification:
			challenge, err := overlayrelay.Challenge(raw)
			if err != nil {
				logger.Errorf("overlay eventsub verification: %s", err.Error())
				return c.NoContent(http.StatusBadRequest)
			}
			// Twitch wants the challenge echoed as raw text, byte for byte.
			if err := c.String(http.StatusOK, challenge); err != nil {
				return err
			}
			// Answering the challenge is what makes Twitch move the
			// subscription from webhook_callback_verification_pending to
			// enabled, so record it now.
			markOverlaySubEnabled(logger, enabled, raw)
			return nil

		case overlayrelay.MessageTypeRevocation:
			logger.Warnf("overlay eventsub subscription revoked: type=%s", header.Get(overlayrelay.HeaderSubscriptionType))
			// Twitch no longer delivers this type for the broadcaster, so stop
			// reporting it to their overlay.
			if subType, broadcasterID, err := overlayrelay.SubscriptionOwner(raw); err != nil {
				logger.Warnf("overlay eventsub revocation: %v", err)
			} else {
				enabled.Set(broadcasterID, subType, false)
			}
			return c.NoContent(http.StatusNoContent)
		}

		// Custom Power-ups are an open-beta event; keep the raw notification at
		// debug so the shape can be re-checked if Twitch changes it, without
		// spamming info logs now that the parser is confirmed.
		if header.Get(overlayrelay.HeaderSubscriptionType) == overlayrelay.SubTypePowerUp {
			logger.Debugf("overlay eventsub power-up raw event: %s", string(raw))
		}

		incoming, err := overlayrelay.ParseNotification(header, raw)
		if err != nil {
			if errors.Is(err, overlayrelay.ErrUnsupportedType) {
				// Acknowledge: retrying will not make us support it, and an
				// error response counts toward Twitch disabling the
				// subscription.
				logger.Debugf("overlay eventsub: %s", err.Error())
				return c.NoContent(http.StatusNoContent)
			}
			logger.Errorf("overlay eventsub parse: %s", err.Error())
			return c.NoContent(http.StatusBadRequest)
		}

		// A delivery proves the subscription is enabled. Usually already
		// recorded, in which case this changes nothing and pushes nothing; it
		// heals a set that missed the verification (for example a list that
		// failed at boot).
		markOverlaySubEnabled(logger, enabled, raw)

		// A redemption for a broadcaster without an overlay device arrives only
		// because they buy coins with channel points (the subscription is kept
		// for that; see ReconcileOverlaySubscriptions). There is no overlay to
		// feed, so it is not logged as an overlay event, which would also
		// replay to a device minted later; it is only credited.
		if incoming.Kind != overlayrelay.KindRedemption || redemptionFeedsOverlay(logger, relay, incoming) {
			if status, done := ingestAndPush(logger, "overlay eventsub", relay, registry, ingestLocks, incoming); done {
				return c.NoContent(status)
			}
		}

		// Channel points -> coins. Runs after the event is durable and pushed
		// (when it feeds an overlay), outside the ingest lock, and regardless of
		// whether the ingest was new: a Twitch retry after a failed credit must
		// still pay, and the per-redemption idempotency key (channel, redemption
		// id; not the message id) stops a double credit however many times or
		// along whichever path the redemption arrives.
		if incoming.Kind == overlayrelay.KindRedemption {
			return c.NoContent(creditRedemption(c.Request().Context(), logger, credits, incoming))
		}

		return c.NoContent(http.StatusNoContent)
	}
}

// markOverlaySubEnabled records the overlay subscription a verified message
// names as enabled for its broadcaster. Types that are not overlay types, and
// messages that name no broadcaster (an outgoing raid), record nothing.
func markOverlaySubEnabled(logger logrus.FieldLogger, enabled *overlayrelay.EnabledSubscriptions, raw []byte) {
	if enabled == nil {
		return
	}
	subType, broadcasterID, err := overlayrelay.SubscriptionOwner(raw)
	if err != nil {
		logger.Warnf("overlay eventsub: read subscription to mark enabled: %v", err)
		return
	}
	if !isOverlayType(subType) {
		return
	}
	enabled.Set(broadcasterID, subType, true)
}

// redemptionFeedsOverlay reports whether a redemption should be ingested into
// the overlay relay log: the broadcaster has an active overlay device. A failed
// lookup fails open (ingest, as before standalone channel points existed): an
// unused log row is better than an overlay missing an alert.
func redemptionFeedsOverlay(logger logrus.FieldLogger, relay eventSubIngester, incoming overlayrelay.Incoming) bool {
	has, err := relay.HasActiveDevice(incoming.BroadcasterUserID)
	if err != nil {
		logger.Warnf("overlay eventsub: active-device check for %s failed, ingesting redemption %s anyway: %v",
			incoming.BroadcasterUserID, incoming.TwitchMessageID, err)
		return true
	}
	return has
}

// ingestAndPush persists the event and fans it out synchronously. Twitch
// allows a few seconds and this is one indexed insert; doing it inline means a
// 2xx genuinely promises the event is durable, so Twitch's retry remains a
// real safety net rather than something we have already discarded.
//
// It holds the broadcaster's ingest lock across append+push so concurrent
// deliveries for the same channel push in seq order; releasing only after the
// push (not just the append) is what keeps the outbox ordered.
//
// done is true when the handler must respond with status right away (an
// unknown broadcaster or an ingest failure). logTag prefixes log lines
// ("overlay eventsub", "overlay extension").
//
// Group Bits goals: this is the one counting point for every Bits source.
// cheer and power_up arrive only through the EventSub webhook and extension
// purchases only through the extension endpoint, and both call this. A Bits
// kind is ingested with IngestWith + GoalEffect, so the goal contribution
// shares the event's transaction and dedupe (a redelivery is not new and
// counts nothing), while a goal failure is rolled back to a savepoint and
// logged without affecting the event or the response (see
// overlayrelay.IngestWith). The goal and goal_unlocked events the effect
// appends are pushed after commit, right after the Bits event, in seq order.
func ingestAndPush(logger logrus.FieldLogger, logTag string, relay eventSubIngester, registry eventSubPusher, ingestLocks *overlayrelay.KeyedMutex, incoming overlayrelay.Incoming) (status int, done bool) {
	// Outside the lock: a DB read that does not need to serialise.
	effect := goalEffectFor(logger, logTag, relay, incoming)

	unlock := ingestLocks.Lock(incoming.BroadcasterUserID)
	defer unlock()

	res, err := ingest(relay, incoming, effect)
	if err != nil {
		if errors.Is(err, overlayrelay.ErrUnknownBroadcaster) {
			logger.Warnf("%s: %s", logTag, err.Error())
			return http.StatusNoContent, true
		}
		// 5xx asks Twitch to retry, which is what we want for a transient
		// database failure.
		logger.Errorf("%s ingest: %s", logTag, err.Error())
		return http.StatusInternalServerError, true
	}
	if res.EffectErr != nil {
		// The event is stored and is pushed below; only the goal contribution
		// was skipped. Ids and the error only: no payload, nothing secret.
		logger.Errorf("[BitsGoals] %s: %s event %s for channel %s stored, goal contribution skipped: %v",
			logTag, incoming.Kind, incoming.TwitchMessageID, incoming.BroadcasterUserID, res.EffectErr)
	}

	if res.IsNew {
		event := res.Event
		registry.Push(event.UserId, overlayrelay.ServerFrame{
			Type:  overlayrelay.MsgEvent,
			Event: &event,
		})
		for i := range res.FollowUps {
			followUp := res.FollowUps[i]
			registry.Push(followUp.UserId, overlayrelay.ServerFrame{
				Type:  overlayrelay.MsgEvent,
				Event: &followUp,
			})
		}
	}
	return http.StatusNoContent, false
}

// goalEffectFor returns the goal-counting effect for a Bits event, or nil for
// every other kind (which then ingests exactly as before, via Ingest).
//
// Goal events are only written for broadcasters with an active overlay device,
// the same gate !slots events use (and that cheer/power_up get implicitly from
// their EventSub subscription). The goal is counted either way. A failed
// device lookup fails open, like slots: an unused log row is better than a
// missing progress update.
func goalEffectFor(logger logrus.FieldLogger, logTag string, relay eventSubIngester, incoming overlayrelay.Incoming) overlayrelay.Effect {
	if !overlayrelay.CountsTowardGoal(incoming.Kind) {
		return nil
	}
	emit, err := relay.HasActiveDevice(incoming.BroadcasterUserID)
	if err != nil {
		logger.Warnf("[BitsGoals] %s: active-device check for %s failed, emitting goal events anyway: %v",
			logTag, incoming.BroadcasterUserID, err)
		emit = true
	}
	// A failed top-contributor lookup only drops the goal_unlocked thank-you
	// name; the contribution and the unlock event still commit.
	warn := func(err error) {
		logger.Warnf("[BitsGoals] %s: %s event %s for channel %s: goal_unlocked sent without top contributor: %v",
			logTag, incoming.Kind, incoming.TwitchMessageID, incoming.BroadcasterUserID, err)
	}
	return overlayrelay.GoalEffect(incoming.BroadcasterUserID, emit, warn)
}

// ingest runs Ingest, or IngestWith when there is an effect.
func ingest(relay eventSubIngester, incoming overlayrelay.Incoming, effect overlayrelay.Effect) (overlayrelay.IngestResult, error) {
	if effect == nil {
		event, isNew, err := relay.Ingest(incoming)
		return overlayrelay.IngestResult{Event: event, IsNew: isNew}, err
	}
	return relay.IngestWith(incoming, effect)
}
