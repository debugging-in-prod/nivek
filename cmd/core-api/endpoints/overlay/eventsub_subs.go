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
	// off from a device mint/revoke or settings save (runSubscriptionJob),
	// counted from when it holds the broadcaster's subscription lock.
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
//
// channel.raid is subscribed for incoming raids only, keyed on
// to_broadcaster_user_id, so code matching a subscription to a broadcaster
// uses EventSubSubscription.OwnerUserID rather than broadcaster_user_id.
var overlaySubTypes = []string{
	overlayrelay.SubTypeCheer,
	overlayrelay.SubTypeRedemption,
	overlayrelay.SubTypePowerUp,
	overlayrelay.SubTypeFollow,
	overlayrelay.SubTypeSubscribe,
	overlayrelay.SubTypeSubGift,
	overlayrelay.SubTypeResub,
	overlayrelay.SubTypeRaid,
}

// overlaySubScope names the broadcaster grant a subscription type needs, for
// the 403 log line. Raids need none.
func overlaySubScope(subType string) string {
	switch subType {
	case overlayrelay.SubTypeCheer, overlayrelay.SubTypePowerUp:
		return "bits:read"
	case overlayrelay.SubTypeRedemption:
		return "channel:read:redemptions"
	case overlayrelay.SubTypeFollow:
		return "moderator:read:followers"
	case overlayrelay.SubTypeSubscribe, overlayrelay.SubTypeSubGift, overlayrelay.SubTypeResub:
		return "channel:read:subscriptions"
	default:
		return "the required scope"
	}
}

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

// NewSubscriptionLocks returns the per-broadcaster lock that serialises every
// change to one broadcaster's overlay EventSub subscriptions made in response
// to a request: subscribe on device mint, unsubscribe on device revoke, and the
// currency-settings redemption sync. routes/register.go builds one and passes
// the same instance to all three.
//
// Without it, two of those jobs for the same broadcaster could interleave and
// drop a subscription that is still needed: a revoke decides to delete the
// redemption subscription (channel points off), a settings save turning
// channel points on runs its create in between (409, already exists), and the
// revoke's delete then removes it. Each job reads the device and settings
// state inside the lock, after the DB write that triggered it, and re-checks
// it right before deleting, so whichever job runs last converges on the
// latest state.
//
// In-process only, like overlayrelay.KeyedMutex itself (single core-api).
func NewSubscriptionLocks() *overlayrelay.KeyedMutex {
	return overlayrelay.NewKeyedMutex()
}

// runSubscriptionJob runs fn detached from the request, holding twitchID's
// subscription lock, with panic recovery. The bounded context
// (overlayBackgroundTTL) starts once the lock is held, so time spent waiting
// behind another job for the same broadcaster never eats into this job's
// Twitch calls.
func runSubscriptionJob(logger logrus.FieldLogger, name string, locks *overlayrelay.KeyedMutex, twitchID string, fn func(context.Context)) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Errorf("%s panic: %v", name, recovered)
		}
	}()
	unlock := locks.Lock(twitchID)
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), overlayBackgroundTTL)
	defer cancel()
	fn(ctx)
}

// createOverlaySub creates one overlay subscription and logs the outcome. A 403
// means the broadcaster authorized before that type's scope was added (bits,
// redemptions, followers, subscriptions) -- it self-heals when they next sign
// in -- so it is logged and skipped, not treated as a failure. A 409 means the
// subscription already exists. Nothing here is fatal, and one type failing
// never stops the caller creating the others.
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
	case overlayrelay.SubTypeFollow:
		res, err = client.SubscribeChannelFollow(ctx, twitchID)
	case overlayrelay.SubTypeSubscribe:
		res, err = client.SubscribeChannelSubscribe(ctx, twitchID)
	case overlayrelay.SubTypeSubGift:
		res, err = client.SubscribeChannelSubscriptionGift(ctx, twitchID)
	case overlayrelay.SubTypeResub:
		res, err = client.SubscribeChannelSubscriptionMessage(ctx, twitchID)
	case overlayrelay.SubTypeRaid:
		res, err = client.SubscribeChannelRaidIncoming(ctx, twitchID)
	default:
		return
	}

	switch {
	case err != nil:
		logger.Errorf("overlay eventsub FAIL %s twitch_id=%s err=%v", subType, twitchID, err)
	case res.StatusCode == http.StatusForbidden:
		logger.Warnf("overlay eventsub %s twitch_id=%s not authorized: broadcaster must re-auth to grant %s", subType, twitchID, overlaySubScope(subType))
	case res.AlreadyExists():
		logger.Infof("overlay eventsub %s already-subscribed twitch_id=%s", subType, twitchID)
	case res.OK():
		logger.Infof("overlay eventsub subscribed %s twitch_id=%s status=%d", subType, twitchID, res.StatusCode)
	default:
		logger.Errorf("overlay eventsub FAIL %s twitch_id=%s status=%d body=%s", subType, twitchID, res.StatusCode, string(res.Body))
	}
}

// subscribeOverlayWebhooks ensures every overlay subscription (overlaySubTypes)
// exists for one broadcaster on the overlay callback.
// Idempotent (409 = already exists). Callers hold the broadcaster's
// subscription lock (runSubscriptionJob).
func subscribeOverlayWebhooks(ctx context.Context, client twitcheventsub.TwitchEventSubClient, twitchID string, logger logrus.FieldLogger) {
	for _, subType := range overlaySubTypes {
		createOverlaySub(ctx, client, subType, twitchID, logger)
	}
}

// unsubscribeOverlayWebhooks deletes the overlay subscriptions a broadcaster no
// longer needs after their last device was revoked. The callback + type filter
// guarantees it never touches the bot's stream/chat subscriptions, which share
// the app but use a different callback. DeleteEventSubSubscription is
// idempotent. Callers hold the broadcaster's subscription lock
// (runSubscriptionJob).
//
// The device and channel-points state is re-checked after listing, right
// before deleting, not taken from the revoke request: a device minted or a
// settings save made since then must win. A broadcaster with an active device
// again (or a failed device lookup) keeps everything. The redemption
// subscription stays when the broadcaster buys coins with channel points
// (keepRedemptionSubscription), which needs it with or without a device.
func unsubscribeOverlayWebhooks(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback, twitchID string, devices deviceChecker, rewards rewardChannels, logger logrus.FieldLogger) {
	subs, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("overlay eventsub: list for unsubscribe twitch_id=%s: %v", twitchID, err)
		return
	}

	hasDevice, err := devices.HasActiveDevice(twitchID)
	if err != nil {
		logger.Warnf("overlay unsubscribe: device lookup for %s failed, subscriptions unchanged: %v", twitchID, err)
		return
	}
	if hasDevice {
		logger.Infof("overlay unsubscribe: %s has an active device again, subscriptions kept", twitchID)
		return
	}
	keepRedemption := keepRedemptionSubscription(ctx, rewards, twitchID, logger)

	for _, sub := range subs {
		if !isOverlaySub(sub, overlayCallback) || sub.OwnerUserID() != twitchID {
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
//     overlay type (overlaySubTypes);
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
			enabled[sub.OwnerUserID()+"|"+sub.Type] = true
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
		if !isOverlaySub(sub, overlayCallback) || want[sub.OwnerUserID()+"|"+sub.Type] {
			continue
		}
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("overlay reconcile: prune %s (%s) broadcaster=%s: %v", sub.ID, sub.Type, sub.OwnerUserID(), err)
		} else {
			logger.Infof("overlay reconcile: pruned %s (%s) broadcaster=%s", sub.ID, sub.Type, sub.OwnerUserID())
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
func NewChannelPointsSubscriptionSync(svc nivek.NivekService, relay overlayrelay.Service, subLocks *overlayrelay.KeyedMutex) func(channelTwitchID string) {
	rewards := slots.NewChannelPointsService(svc)
	return func(channelTwitchID string) {
		cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig)
		if !ok || !overlayConfigured(cfg) || strings.TrimSpace(channelTwitchID) == "" {
			return
		}
		go runSubscriptionJob(svc.Logger(), "channel points subscription sync", subLocks, channelTwitchID, func(ctx context.Context) {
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
// Callers hold the broadcaster's subscription lock (runSubscriptionJob), so it
// never interleaves with a device mint's subscribe or a revoke's unsubscribe.
// When channel points are off, the settings and device state are re-checked
// after listing, right before deleting. A failed settings or device lookup
// changes nothing: a missing subscription is created by the next save or boot
// reconcile, and an unneeded one only delivers redemptions that credit
// nothing.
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

	subs, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("channel points eventsub: list for %s: %v", twitchID, err)
		return
	}
	var ours []twitcheventsub.EventSubSubscription
	for _, sub := range subs {
		if isOverlaySub(sub, overlayCallback) && sub.Type == overlayrelay.SubTypeRedemption && sub.OwnerUserID() == twitchID {
			ours = append(ours, sub)
		}
	}
	if len(ours) == 0 {
		return
	}

	// Re-check right before deleting. Off: the overlay still needs the
	// subscription if a device is active, and channel points may have been
	// turned back on since the first read.
	hasDevice, err := devices.HasActiveDevice(twitchID)
	if err != nil {
		logger.Warnf("channel points eventsub: device lookup for %s failed, subscription unchanged: %v", twitchID, err)
		return
	}
	if hasDevice {
		return
	}
	if configured, err = rewards.RewardConfigured(ctx, twitchID); err != nil || configured {
		if err != nil {
			logger.Warnf("channel points eventsub: settings re-check for %s failed, subscription unchanged: %v", twitchID, err)
		}
		return
	}
	for _, sub := range ours {
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("channel points eventsub: delete %s twitch_id=%s: %v", sub.ID, twitchID, err)
		} else {
			logger.Infof("channel points eventsub: deleted %s twitch_id=%s: channel points off and no overlay device", sub.ID, twitchID)
		}
	}
}
