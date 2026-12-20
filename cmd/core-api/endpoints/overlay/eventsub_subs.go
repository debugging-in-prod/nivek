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
// currency-settings redemption sync, and the boot-time reconcile. main.go
// builds one and passes the same instance to all of them (through
// routes.RegisterRoutes for the request-driven three).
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

// createOverlaySub creates one overlay subscription, logs the outcome and
// records it in enabled (nil = not tracked). A 403 means the broadcaster has
// not granted that type's scope (bits, redemptions, followers, subscriptions),
// usually because they authorized before it was requested, so it is logged and
// skipped, not treated as a failure. It is retried at the next core-api
// restart (boot reconcile) or overlay device mint; the redemption type of a
// broadcaster who buys coins with channel points is also retried when they
// sign in again or save their currency settings. A 409 means the
// subscription already exists. Nothing here is fatal, and one type failing
// never stops the caller creating the others.
//
// A 2xx (202 Accepted) leaves enabled as it was: the new subscription is
// webhook_callback_verification_pending, and the type is recorded only once
// verification succeeds (the eventsub handler marks it when it answers
// Twitch's challenge), a later list shows it "enabled", or a notification
// arrives for it. It must not clear the type either: the verification request
// can reach the eventsub handler before this create's response is read. A 403,
// a transport error or any other failure clears it. A 409 leaves it as it was:
// it says a subscription exists but not whether it is enabled, so the caller's
// list (seeded before creating) is what decides.
func createOverlaySub(ctx context.Context, client twitcheventsub.TwitchEventSubClient, subType, twitchID string, logger logrus.FieldLogger, enabled *overlayrelay.EnabledSubscriptions) {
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
		enabled.Set(twitchID, subType, false)
	case res.StatusCode == http.StatusForbidden:
		logger.Warnf("overlay eventsub %s twitch_id=%s not authorized: broadcaster must re-auth to grant %s, then it is retried at the next core-api restart or device mint", subType, twitchID, overlaySubScope(subType))
		enabled.Set(twitchID, subType, false)
	case res.AlreadyExists():
		logger.Infof("overlay eventsub %s already-subscribed twitch_id=%s", subType, twitchID)
	case res.OK():
		logger.Infof("overlay eventsub subscribed %s twitch_id=%s status=%d, enabled once webhook verification completes", subType, twitchID, res.StatusCode)
	default:
		logger.Errorf("overlay eventsub FAIL %s twitch_id=%s status=%d body=%s", subType, twitchID, res.StatusCode, string(res.Body))
		enabled.Set(twitchID, subType, false)
	}
}

// enabledOverlayTypes returns the overlay types the list shows as enabled for
// twitchID on the overlay callback.
func enabledOverlayTypes(subs []twitcheventsub.EventSubSubscription, overlayCallback, twitchID string) []string {
	var out []string
	for _, sub := range subs {
		if isOverlaySub(sub, overlayCallback) && sub.Status == twitcheventsub.StatusEnabled && sub.OwnerUserID() == twitchID {
			out = append(out, sub.Type)
		}
	}
	return out
}

// subscribeOverlayWebhooks ensures every overlay subscription (overlaySubTypes)
// exists for one broadcaster on the overlay callback, and records which are
// enabled in enabled (nil = not tracked). Idempotent (409 = already exists).
// Callers hold the broadcaster's subscription lock (runSubscriptionJob).
//
// It lists first: the types Twitch already shows enabled seed the tracked set
// and are not created again; every other type is created. If the list fails,
// nothing is seeded and every type is created. A create Twitch accepts is
// recorded only once its webhook verification completes (see
// createOverlaySub); a failed one is cleared.
func subscribeOverlayWebhooks(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback, twitchID string, logger logrus.FieldLogger, enabled *overlayrelay.EnabledSubscriptions) {
	already := make(map[string]bool)
	version := enabled.Version(twitchID)
	subs, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Warnf("overlay eventsub: list before subscribe twitch_id=%s failed, creating every type: %v", twitchID, err)
	} else {
		types := enabledOverlayTypes(subs, overlayCallback, twitchID)
		enabled.SeedIfUnchanged(twitchID, version, types)
		for _, t := range types {
			already[t] = true
		}
	}
	for _, subType := range overlaySubTypes {
		if already[subType] {
			continue
		}
		createOverlaySub(ctx, client, subType, twitchID, logger, enabled)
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
//
// Each type deleted is cleared from enabled (nil = not tracked).
func unsubscribeOverlayWebhooks(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback, twitchID string, devices deviceChecker, rewards rewardChannels, logger logrus.FieldLogger, enabled *overlayrelay.EnabledSubscriptions) {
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
			enabled.Set(twitchID, sub.Type, false)
		}
	}
}

// isOverlaySub reports whether a subscription is one of ours: an overlay type on
// the overlay callback over webhook transport.
func isOverlaySub(sub twitcheventsub.EventSubSubscription, overlayCallback string) bool {
	if sub.Transport.Method != "webhook" || sub.Transport.Callback != overlayCallback {
		return false
	}
	return isOverlayType(sub.Type)
}

// isOverlayType reports whether subType is one of overlaySubTypes.
func isOverlayType(subType string) bool {
	for _, t := range overlaySubTypes {
		if subType == t {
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
//
// subLocks is the same per-broadcaster subscription lock the request-driven
// jobs use (NewSubscriptionLocks), and enabled the same tracker the connect
// endpoint reads; main.go passes both from the instances it hands to
// routes.RegisterRoutes. If the pass aborts before Twitch's list is read,
// nothing is recorded, so overlays report no confirmed types.
func ReconcileOverlaySubscriptions(ctx context.Context, cfg coreconfig.CoreAPIConfig, relay overlayrelay.Service, rewards rewardChannels, subLocks *overlayrelay.KeyedMutex, enabled *overlayrelay.EnabledSubscriptions, logger *logrus.Logger) {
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

	reconcileSubscriptions(ctx, client, cfg.OverlayEventSubCallbackURL, ids, rewardIDs, logger, subLocks, enabled)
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
//
// It also records the enabled types per broadcaster in tracked (nil = not
// tracked): the types the list shows enabled seed each wanted broadcaster's
// set, then each failed create and each prune updates it (an accepted create
// is recorded when its webhook verification completes; see createOverlaySub).
// The seed is what tells an overlay that connected before the reconcile
// finished: the tracker's OnChange hook pushes it a "subscriptions" frame. Each broadcaster's seed,
// creates and prunes run under their subscription lock (subLocks; nil = no
// locking, for tests), so they never interleave with a device mint, revoke or
// settings save for the same broadcaster. The list is read once, before any
// lock, so the seed replaces the set only if nothing was recorded for that
// broadcaster since; otherwise only the listed types not written since are
// merged in (EnabledSubscriptions.SeedIfUnchanged).
func reconcileSubscriptions(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback string, activeIDs, rewardIDs []string, logger logrus.FieldLogger, subLocks *overlayrelay.KeyedMutex, tracked *overlayrelay.EnabledSubscriptions) {
	lock := func(id string) func() {
		if subLocks == nil {
			return func() {}
		}
		return subLocks.Lock(id)
	}

	// Versions are read before listing, so a write made while the list is
	// stale makes the seed below skip that broadcaster.
	versions := make(map[string]uint64)
	for _, ids := range [][]string{activeIDs, rewardIDs} {
		for _, id := range ids {
			if _, seen := versions[id]; !seen && id != "" {
				versions[id] = tracked.Version(id)
			}
		}
	}

	existing, err := client.ListEventSubSubscriptions(ctx)
	if err != nil {
		logger.Errorf("overlay reconcile: list subscriptions: %v", err)
		return
	}

	// Index the enabled overlay subs already present, keyed by broadcaster+type,
	// so we only POST creates for genuinely missing ones.
	enabled := make(map[string]bool)
	enabledByID := make(map[string][]string)
	for _, sub := range existing {
		if isOverlaySub(sub, overlayCallback) && sub.Status == twitcheventsub.StatusEnabled {
			enabled[sub.OwnerUserID()+"|"+sub.Type] = true
			enabledByID[sub.OwnerUserID()] = append(enabledByID[sub.OwnerUserID()], sub.Type)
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

	// Group the wanted keys by broadcaster, keeping creation order, so each
	// broadcaster's seed and creates run under one hold of their lock.
	var idOrder []string
	byID := make(map[string][]string)
	for _, k := range order {
		id, subType, _ := strings.Cut(k, "|")
		if _, seen := byID[id]; !seen {
			idOrder = append(idOrder, id)
		}
		byID[id] = append(byID[id], subType)
	}
	for _, id := range idOrder {
		unlock := lock(id)
		tracked.SeedIfUnchanged(id, versions[id], enabledByID[id])
		for _, subType := range byID[id] {
			if enabled[id+"|"+subType] {
				continue
			}
			createOverlaySub(ctx, client, subType, id, logger, tracked)
		}
		unlock()
	}

	// Prune overlay subs nobody needs.
	for _, sub := range existing {
		if !isOverlaySub(sub, overlayCallback) || want[sub.OwnerUserID()+"|"+sub.Type] {
			continue
		}
		unlock := lock(sub.OwnerUserID())
		if err := client.DeleteEventSubSubscription(ctx, sub.ID); err != nil {
			logger.Errorf("overlay reconcile: prune %s (%s) broadcaster=%s: %v", sub.ID, sub.Type, sub.OwnerUserID(), err)
		} else {
			logger.Infof("overlay reconcile: pruned %s (%s) broadcaster=%s", sub.ID, sub.Type, sub.OwnerUserID())
			tracked.Set(sub.OwnerUserID(), sub.Type, false)
		}
		unlock()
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
// overlay relay shipped). A 403 is logged; the broadcaster must sign in again
// to grant it. routes/register.go also runs this hook after every sign-in, so
// that sign-in creates the subscription (as would the next settings save,
// boot-time reconcile or device mint).
func NewChannelPointsSubscriptionSync(svc nivek.NivekService, relay overlayrelay.Service, subLocks *overlayrelay.KeyedMutex, enabled *overlayrelay.EnabledSubscriptions) func(channelTwitchID string) {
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
			syncRedemptionSubscription(ctx, client, cfg.OverlayEventSubCallbackURL, channelTwitchID, rewards, relay, svc.Logger(), enabled)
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
//
// A failed create and each delete are recorded in enabled (nil = not
// tracked); an accepted create is recorded once its webhook verification
// completes (see createOverlaySub).
func syncRedemptionSubscription(ctx context.Context, client twitcheventsub.TwitchEventSubClient, overlayCallback, twitchID string, rewards rewardChannels, devices deviceChecker, logger logrus.FieldLogger, enabled *overlayrelay.EnabledSubscriptions) {
	configured, err := rewards.RewardConfigured(ctx, twitchID)
	if err != nil {
		logger.Warnf("channel points eventsub: settings lookup for %s failed, subscription unchanged: %v", twitchID, err)
		return
	}
	if configured {
		createOverlaySub(ctx, client, overlayrelay.SubTypeRedemption, twitchID, logger, enabled)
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
			enabled.Set(twitchID, sub.Type, false)
		}
	}
}
