package overlay

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

const (
	// overlayBackgroundTTL bounds a fire-and-forget subscribe/unsubscribe kicked
	// off from a device mint/revoke, so it can never outlive the request by much.
	overlayBackgroundTTL = 20 * time.Second
	// reconcileTimeout bounds the whole boot-time reconcile pass.
	reconcileTimeout = 2 * time.Minute
)

// overlaySubTypes are the EventSub subscription types the overlay relay ingests.
// They must equal the types the ingest handler parses (overlayrelay.SubType*).
//
// The redemption type also feeds channel points -> coins, so it is kept for
// broadcasters who opted into that without an overlay device (see
// ReconcileOverlaySubscriptions). It lives on this same callback, never on the
// bot's /eventsub: Twitch allows one subscription per type+condition per app
// whatever the callback, so a second one there would get 409 and the two
// paths would fight over it.
var overlaySubTypes = []string{overlayrelay.SubTypeCheer, overlayrelay.SubTypeRedemption, overlayrelay.SubTypePowerUp}

// overlayConfigured reports whether the overlay relay's dedicated EventSub secret
// and callback are both set. Empty means the relay is disabled; we never build a
// client then, partly because twitcheventsub.NewClient would default a blank
// callback to the BOT's /eventsub.
func overlayConfigured(cfg coreconfig.CoreAPIConfig) bool {
	return cfg.OverlayEventSubSecret != "" && cfg.OverlayEventSubCallbackURL != ""
}

// newOverlayEventSubClient builds a twitcheventsub client whose transport points
// at the OVERLAY callback + secret (not the bot's). Callers must have checked
// overlayConfigured first.
func newOverlayEventSubClient(cfg coreconfig.CoreAPIConfig) (twitcheventsub.TwitchEventSubClient, error) {
	if !overlayConfigured(cfg) {
		return nil, errors.New("overlay eventsub secret/callback not configured")
	}
	return twitcheventsub.NewClient(twitcheventsub.Config{
		ClientID:       cfg.TwitchClientID,
		ClientSecret:   cfg.TwitchClientSecret,
		EventSubSecret: cfg.OverlayEventSubSecret,
		CallbackURL:    cfg.OverlayEventSubCallbackURL,
	})
}

// runOverlayBackground runs fn detached from the request with a bounded context
// and panic recovery. Mirrors the auth package's runBackground; kept local so
// this feature does not reach into that package.
func runOverlayBackground(logger *logrus.Logger, name string, fn func(context.Context)) {
	ctx, cancel := context.WithTimeout(context.Background(), overlayBackgroundTTL)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Errorf("%s panic: %v", name, recovered)
		}
	}()
	fn(ctx)
}

// createOverlaySub creates one overlay subscription and logs the outcome. A 403
// means the broadcaster authorized before the cheer/redemption scopes were added
// -- it self-heals when they next sign in -- so it is logged and skipped, not
// treated as a failure. A 409 means the subscription already exists.
func createOverlaySub(ctx context.Context, client twitcheventsub.TwitchEventSubClient, subType, twitchID string, logger logrus.FieldLogger) {
	var (
		res twitcheventsub.SubscribeResult
		err error
	)
	switch subType {
	case overlayrelay.SubTypeCheer:
		res, err = client.SubscribeChannelCheer(ctx, twitchID)
	case overlayrelay.SubTypeRedemption:
		res, err = client.SubscribeChannelPointsRedemptionAdd(ctx, twitchID)
	case overlayrelay.SubTypePowerUp:
		res, err = client.SubscribeCustomPowerUpRedemptionAdd(ctx, twitchID)
	default:
		return
	}

	switch {
	case err != nil:
		logger.Errorf("overlay eventsub FAIL %s twitch_id=%s err=%v", subType, twitchID, err)
	case res.StatusCode == http.StatusForbidden:
		logger.Warnf("overlay eventsub %s twitch_id=%s not authorized: broadcaster must re-auth to grant bits:read/channel:read:redemptions", subType, twitchID)
	case res.AlreadyExists():
		logger.Infof("overlay eventsub %s already-subscribed twitch_id=%s", subType, twitchID)
	case res.OK():
		logger.Infof("overlay eventsub subscribed %s twitch_id=%s status=%d", subType, twitchID, res.StatusCode)
	default:
		logger.Errorf("overlay eventsub FAIL %s twitch_id=%s status=%d body=%s", subType, twitchID, res.StatusCode, string(res.Body))
	}
}

// subscribeOverlayWebhooks ensures the cheer + redemption subscriptions exist for
// one broadcaster on the overlay callback. Idempotent (409 = already exists).
func subscribeOverlayWebhooks(ctx context.Context, cfg coreconfig.CoreAPIConfig, twitchID string, logger *logrus.Logger) {
	if !overlayConfigured(cfg) {
		return
	}
	client, err := newOverlayEventSubClient(cfg)
	if err != nil {
		logger.Errorf("overlay eventsub: create client: %s", err.Error())
		return
	}
	for _, subType := range overlaySubTypes {
		createOverlaySub(ctx, client, subType, twitchID, logger)
	}
}

// unsubscribeOverlayWebhooks deletes the overlay cheer/redemption subscriptions
// for one broadcaster. The callback + type filter guarantees it never touches the
// bot's stream/chat subscriptions, which share the app but use a different
// callback. DeleteEventSubSubscription is idempotent.
//
// keepRedemption leaves the channel-point redemption subscription in place: the
// broadcaster still buys coins with channel points (channel_points_reward_id is
// set), which needs that subscription with or without an overlay device.
func unsubscribeOverlayWebhooks(ctx context.Context, cfg coreconfig.CoreAPIConfig, twitchID string, keepRedemption bool, logger *logrus.Logger) {
	if !overlayConfigured(cfg) {
		return
	}
	client, err := newOverlayEventSubClient(cfg)
	if err != nil {
		logger.Errorf("overlay eventsub: create client: %s", err.Error())
		return
	}
	subs, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("overlay eventsub: list for unsubscribe twitch_id=%s: %v", twitchID, err)
		return
	}
	for _, sub := range subs {
		if !isOverlaySub(sub, cfg.OverlayEventSubCallbackURL) || sub.Condition.BroadcasterUserID != twitchID {
			continue
		}
		if keepRedemption && sub.Type == overlayrelay.SubTypeRedemption {
			logger.Infof("overlay eventsub: kept %s (%s) twitch_id=%s: channel points buy coins", sub.ID, sub.Type, twitchID)
			continue
		}
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("overlay eventsub: delete %s (%s) twitch_id=%s: %v", sub.ID, sub.Type, twitchID, err)
		} else {
			logger.Infof("overlay eventsub: deleted %s (%s) twitch_id=%s", sub.ID, sub.Type, twitchID)
		}
	}
}

// isOverlaySub reports whether a subscription is one of ours: an overlay type on
// the overlay callback over webhook transport.
func isOverlaySub(sub twitcheventsub.EventSubSubscription, overlayCallback string) bool {
	if sub.Transport.Method != "webhook" || sub.Transport.Callback != overlayCallback {
		return false
	}
	for _, t := range overlaySubTypes {
		if sub.Type == t {
			return true
		}
	}
	return false
}

// rewardChannels is the part of slots.NivekChannelPointsService the
// subscription code uses: which broadcasters buy coins with channel points.
type rewardChannels interface {
	RewardConfigured(ctx context.Context, channelTwitchID string) (bool, error)
	RewardChannels(ctx context.Context) ([]string, error)
}

// ReconcileOverlaySubscriptions converges Twitch's overlay subscriptions with
// who needs them:
//
//   - a broadcaster who runs an overlay (holds an active device) gets every
//     overlay type (cheer, redemption, power-up);
//   - a broadcaster who buys coins with channel points
//     (channel_currency_settings.channel_points_reward_id set) but has no
//     device gets only the redemption subscription, so their redemptions are
//     credited without an overlay.
//
// It creates any missing subscription and prunes overlay subscriptions nobody
// needs any more (orphans from a failed revoke-delete, a cheer subscription
// left after the last device went, a redemption subscription after channel
// points were turned off). It is a no-op when the relay is unconfigured, and is
// safe to run on every boot (409 = already exists, delete is idempotent).
//
// If the channel-points columns are missing (ErrSchemaNotMigrated) no channel
// can have opted in, so only devices count. Any other failure to list the
// opted-in channels aborts the pass rather than pruning their subscriptions.
func ReconcileOverlaySubscriptions(ctx context.Context, cfg coreconfig.CoreAPIConfig, relay overlayrelay.Service, rewards rewardChannels, logger *logrus.Logger) {
	if !overlayConfigured(cfg) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Errorf("overlay reconcile panic: %v", recovered)
		}
	}()

	ids, err := relay.BroadcastersWithActiveDevices()
	if err != nil {
		logger.Errorf("overlay reconcile: list broadcasters: %v", err)
		return
	}

	rewardIDs, ok := listRewardChannels(ctx, rewards, logger)
	if !ok {
		return
	}

	client, err := newOverlayEventSubClient(cfg)
	if err != nil {
		logger.Errorf("overlay reconcile: create client: %v", err)
		return
	}

	reconcileSubscriptions(ctx, client, cfg.OverlayEventSubCallbackURL, ids, rewardIDs, logger)
}

// listRewardChannels returns the broadcasters who buy coins with channel
// points. ok is false when the list could not be read and the caller must not
// prune on it.
func listRewardChannels(ctx context.Context, rewards rewardChannels, logger logrus.FieldLogger) (ids []string, ok bool) {
	if rewards == nil {
		return nil, true
	}
	ids, err := rewards.RewardChannels(ctx)
	switch {
	case err == nil:
		return ids, true
	case errors.Is(err, slots.ErrSchemaNotMigrated):
		logger.Warnf("overlay reconcile: channel points columns missing, reconciling overlay devices only: %v", err)
		return nil, true
	default:
		logger.Errorf("overlay reconcile: list channel points channels: %v", err)
		return nil, false
	}
}

// reconcileSubscriptions is the pure convergence step over a given client:
// create the missing subs (every overlay type for activeIDs, the redemption
// type for rewardIDs) and prune overlay subs no broadcaster needs. Split out so
// it can be tested with a fake client.
func reconcileSubscriptions(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback string, activeIDs, rewardIDs []string, logger logrus.FieldLogger) {
	existing, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("overlay reconcile: list subscriptions: %v", err)
		return
	}

	// Index the enabled overlay subs already present, keyed by broadcaster+type,
	// so we only POST creates for genuinely missing ones.
	enabled := make(map[string]bool)
	for _, sub := range existing {
		if isOverlaySub(sub, overlayCallback) && sub.Status == twitcheventsub.StatusEnabled {
			enabled[sub.Condition.BroadcasterUserID+"|"+sub.Type] = true
		}
	}

	// want is every broadcaster+type that should exist, in creation order.
	want := make(map[string]bool)
	var order []string
	add := func(id, subType string) {
		k := id + "|" + subType
		if id == "" || want[k] {
			return
		}
		want[k] = true
		order = append(order, k)
	}
	for _, id := range activeIDs {
		for _, subType := range overlaySubTypes {
			add(id, subType)
		}
	}
	for _, id := range rewardIDs {
		add(id, overlayrelay.SubTypeRedemption)
	}

	for _, k := range order {
		if enabled[k] {
			continue
		}
		id, subType, _ := strings.Cut(k, "|")
		createOverlaySub(ctx, client, subType, id, logger)
	}

	// Prune overlay subs nobody needs.
	for _, sub := range existing {
		if !isOverlaySub(sub, overlayCallback) || want[sub.Condition.BroadcasterUserID+"|"+sub.Type] {
			continue
		}
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("overlay reconcile: prune %s (%s) broadcaster=%s: %v", sub.ID, sub.Type, sub.Condition.BroadcasterUserID, err)
		} else {
			logger.Infof("overlay reconcile: pruned %s (%s) broadcaster=%s", sub.ID, sub.Type, sub.Condition.BroadcasterUserID)
		}
	}

	logger.Infof("overlay reconcile: complete for %d broadcaster(s) with active devices, %d buying coins with channel points", len(activeIDs), len(rewardIDs))
}

// deviceChecker is the part of overlayrelay.Service the redemption
// subscription sync uses.
type deviceChecker interface {
	HasActiveDevice(broadcasterTwitchID string) (bool, error)
}

// NewChannelPointsSubscriptionSync returns a hook for the dashboard currency
// settings save: after a broadcaster saves, it makes their channel-point
// redemption subscription match the saved settings, in the background
// (bounded, panic-recovered, never failing the save). With a reward id set it
// ensures the subscription exists on the overlay callback even without an
// overlay device; with channel points off and no device it deletes it. It is a
// no-op when the overlay relay is unconfigured.
//
// The subscription uses the app token; Twitch accepts it only if the
// broadcaster granted channel:read:redemptions at sign-in (requested since the
// overlay relay shipped). A 403 is logged and the broadcaster must sign in
// again; the boot-time reconcile retries.
func NewChannelPointsSubscriptionSync(svc nivek.NivekService, relay overlayrelay.Service) func(channelTwitchID string) {
	rewards := slots.NewChannelPointsService(svc)
	return func(channelTwitchID string) {
		cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig)
		if !ok || !overlayConfigured(cfg) || strings.TrimSpace(channelTwitchID) == "" {
			return
		}
		go runOverlayBackground(svc.Logger(), "channel points subscription sync", func(ctx context.Context) {
			client, err := newOverlayEventSubClient(cfg)
			if err != nil {
				svc.Logger().Errorf("channel points eventsub: create client: %v", err)
				return
			}
			syncRedemptionSubscription(ctx, client, cfg.OverlayEventSubCallbackURL, channelTwitchID, rewards, relay, svc.Logger())
		})
	}
}

// syncRedemptionSubscription is the testable body of the settings-save hook.
// A failed settings or device lookup changes nothing: a missing subscription
// is created by the next save or boot reconcile, and an unneeded one only
// delivers redemptions that credit nothing.
func syncRedemptionSubscription(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback, twitchID string, rewards rewardChannels, devices deviceChecker, logger logrus.FieldLogger) {
	configured, err := rewards.RewardConfigured(ctx, twitchID)
	if err != nil {
		logger.Warnf("channel points eventsub: settings lookup for %s failed, subscription unchanged: %v", twitchID, err)
		return
	}
	if configured {
		createOverlaySub(ctx, client, overlayrelay.SubTypeRedemption, twitchID, logger)
		return
	}

	// Off: the overlay still needs the subscription if a device is active.
	hasDevice, err := devices.HasActiveDevice(twitchID)
	if err != nil {
		logger.Warnf("channel points eventsub: device lookup for %s failed, subscription unchanged: %v", twitchID, err)
		return
	}
	if hasDevice {
		return
	}
	subs, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("channel points eventsub: list for %s: %v", twitchID, err)
		return
	}
	for _, sub := range subs {
		if !isOverlaySub(sub, overlayCallback) || sub.Type != overlayrelay.SubTypeRedemption || sub.Condition.BroadcasterUserID != twitchID {
			continue
		}
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("channel points eventsub: delete %s twitch_id=%s: %v", sub.ID, twitchID, err)
		} else {
			logger.Infof("channel points eventsub: deleted %s twitch_id=%s: channel points off and no overlay device", sub.ID, twitchID)
		}
	}
}
