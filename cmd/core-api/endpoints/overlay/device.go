package overlay

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/utilities"
)

type createDeviceRequest struct {
	Label string `json:"label"`
}

type createDeviceResponse struct {
	Device overlayrelay.Device `json:"device"`
	// Token is returned exactly once, on creation. It is not recoverable
	// afterwards -- only its hash is stored -- so the dashboard must make the
	// streamer copy it now.
	Token string `json:"token"`
}

// deviceView is a registered device plus whether it is the one currently
// attached. One overlay per streamer is live at a time, so at most one device
// in the list is connected.
type deviceView struct {
	overlayrelay.Device
	Connected bool `json:"connected"`
}

// NewCreateDeviceEndpoint mints an overlay device token for the signed-in
// broadcaster. Minting replaces: it revokes any prior active token (one live
// overlay per streamer), so any overlay still connected on the old token is now
// using a revoked one and is dropped here, as revoke does.
//
// subLocks is the shared per-broadcaster subscription lock
// (NewSubscriptionLocks); routes/register.go passes the same instance to
// mint, revoke and the currency-settings sync. enabled is the shared tracker
// of confirmed overlay subscription types the connect endpoint reports.
func NewCreateDeviceEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, subLocks *overlayrelay.KeyedMutex, enabled *overlayrelay.EnabledSubscriptions) echo.HandlerFunc {
	return func(c echo.Context) error {
		account, err := utilities.GetUserFromContext(c, svc.Logger())
		if err != nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}

		var request createDeviceRequest
		if err := c.Bind(&request); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}
		// Count characters, not bytes: the column is VARCHAR(100) characters, so a
		// byte length would over-strictly reject valid multibyte labels (emoji,
		// non-Latin scripts).
		if utf8.RuneCountInString(request.Label) > 100 {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "label must be 100 characters or fewer"})
		}

		token, device, err := relay.CreateDevice(account.Id, request.Label)
		if err != nil {
			svc.Logger().Errorf("create overlay device for user %d: %s", account.Id, err.Error())
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "could not create device"})
		}

		// The just-minted token has not connected yet, so any live connection for
		// this user is on the token we just revoked. Drop it so the stale overlay
		// stops immediately; the streamer reconnects with the new token.
		if oldID, ok := registry.ConnectedDeviceID(account.Id); ok {
			registry.DisconnectDevice(account.Id, oldID)
		}

		// Minting a token means this broadcaster now runs the overlay, so ensure
		// their cheer/redemption subscriptions exist. Fire-and-forget: a
		// subscription failure (or a broadcaster on the old scope set) must never
		// fail the mint. Runs under the broadcaster's subscription lock, after
		// the device row is written, so a concurrent revoke or settings save
		// cannot delete what this creates.
		if account.TwitchID != nil && *account.TwitchID != "" {
			if cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig); ok && overlayConfigured(cfg) {
				twitchID := *account.TwitchID
				go runSubscriptionJob(svc.Logger(), "overlay subscribe on mint", subLocks, twitchID, func(ctx context.Context) {
					client, err := newOverlayEventSubClient(cfg)
					if err != nil {
						svc.Logger().Errorf("overlay eventsub: create client: %v", err)
						return
					}
					subscribeOverlayWebhooks(ctx, client, cfg.OverlayEventSubCallbackURL, twitchID, svc.Logger(), enabled)
				})
			}
		}

		return c.JSON(http.StatusCreated, createDeviceResponse{Device: device, Token: token})
	}
}

// NewListDevicesEndpoint lists the signed-in broadcaster's active devices.
func NewListDevicesEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry) echo.HandlerFunc {
	return func(c echo.Context) error {
		account, err := utilities.GetUserFromContext(c, svc.Logger())
		if err != nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}

		devices, err := relay.ListDevices(account.Id)
		if err != nil {
			svc.Logger().Errorf("list overlay devices for user %d: %s", account.Id, err.Error())
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "could not list devices"})
		}

		// Which device is live comes straight off the connection registry: with
		// one instance the map is the truth, so this needs no heartbeat table and
		// no TTL to guess at. Annotate each device so the dashboard can show which
		// machine is attached, not just whether some machine is.
		connectedID, isConnected := registry.ConnectedDeviceID(account.Id)
		views := make([]deviceView, len(devices))
		for i, d := range devices {
			views[i] = deviceView{Device: d, Connected: isConnected && d.Id == connectedID}
		}

		return c.JSON(http.StatusOK, map[string]any{"devices": views})
	}
}

// NewRevokeDeviceEndpoint revokes one of the signed-in broadcaster's devices.
// subLocks is the shared per-broadcaster subscription lock (see
// NewCreateDeviceEndpoint).
func NewRevokeDeviceEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, subLocks *overlayrelay.KeyedMutex, enabled *overlayrelay.EnabledSubscriptions) echo.HandlerFunc {
	rewards := slots.NewChannelPointsService(svc)
	return func(c echo.Context) error {
		account, err := utilities.GetUserFromContext(c, svc.Logger())
		if err != nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}

		deviceID, err := strconv.Atoi(c.Param("id"))
		if err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid device id"})
		}

		// Scoped by user id, so a guessed device id belonging to someone else
		// is a 404 rather than a revocation.
		if err := relay.RevokeDevice(account.Id, deviceID); err != nil {
			if errors.Is(err, overlayrelay.ErrDeviceNotFound) {
				return c.JSON(http.StatusNotFound, map[string]string{"error": "device not found"})
			}
			svc.Logger().Errorf("revoke overlay device %d for user %d: %s", deviceID, account.Id, err.Error())
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "could not revoke device"})
		}

		// Revocation is only enforced at the handshake, so an already-connected
		// overlay would keep receiving events on its open socket until it next
		// reconnected. Tear it down now if this is the attached device, making
		// revocation effective immediately.
		registry.DisconnectDevice(account.Id, deviceID)

		// If that was the broadcaster's last active device, they no longer run the
		// overlay, so remove their cheer/redemption subscriptions. Fire-and-forget:
		// cleanup must never fail the revoke. The redemption subscription stays
		// when the broadcaster buys coins with channel points (or when that
		// lookup fails: an extra subscription credits nothing, a missing one
		// loses credits until the next reconcile). Runs under the broadcaster's
		// subscription lock and re-checks devices and settings right before
		// deleting (unsubscribeOverlayWebhooks), so a device minted or a
		// settings save made meanwhile keeps what it needs.
		if account.TwitchID != nil && *account.TwitchID != "" {
			if cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig); ok && overlayConfigured(cfg) {
				if remaining, listErr := relay.ListDevices(account.Id); listErr == nil && len(remaining) == 0 {
					twitchID := *account.TwitchID
					go runSubscriptionJob(svc.Logger(), "overlay unsubscribe on revoke", subLocks, twitchID, func(ctx context.Context) {
						client, err := newOverlayEventSubClient(cfg)
						if err != nil {
							svc.Logger().Errorf("overlay eventsub: create client: %v", err)
							return
						}
						unsubscribeOverlayWebhooks(ctx, client, cfg.OverlayEventSubCallbackURL, twitchID, relay, rewards, svc.Logger(), enabled)
					})
				}
			}
		}

		return c.NoContent(http.StatusNoContent)
	}
}

// keepRedemptionSubscription reports whether a broadcaster's redemption
// subscription must survive their last device being revoked: they buy coins
// with channel points. A failed lookup keeps it (fail safe for credits).
func keepRedemptionSubscription(ctx context.Context, rewards rewardChannels, twitchID string, logger logrus.FieldLogger) bool {
	configured, err := rewards.RewardConfigured(ctx, twitchID)
	if err != nil {
		if !errors.Is(err, slots.ErrSchemaNotMigrated) {
			logger.Warnf("overlay unsubscribe: channel points lookup for %s failed, keeping the redemption subscription: %v", twitchID, err)
			return true
		}
		return false
	}
	return configured
}
