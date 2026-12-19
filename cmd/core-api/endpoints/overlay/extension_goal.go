package overlay

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitchext"
)

const (
	// extensionGoalTimeout bounds one goal lookup, like the dashboard /goal.
	extensionGoalTimeout = 5 * time.Second
	// extensionGoalCacheTTL is how long one channel's answer is reused. Every
	// viewer with the panel open polls the same channel, so this caps the DB
	// at about one goal lookup per channel per TTL however many viewers there
	// are. Short enough that a viewer who just used Bits sees the new total
	// on the panel's next refresh.
	extensionGoalCacheTTL = 5 * time.Second
	// extensionGoalCacheMax caps the cache. Keys are channel ids from verified
	// Twitch tokens (only channels with the extension installed), so this is
	// a backstop, not an expected size.
	extensionGoalCacheMax = 1000
)

// errExtensionDisabled means OVERLAY_EXTENSION_* is unset.
var errExtensionDisabled = errors.New("overlay extension not configured")

// extensionGoal is the viewer-facing goal: only what the panel draws. No ids,
// no effect key, no channel id.
type extensionGoal struct {
	Title      string     `json:"title"`
	Target     int64      `json:"target"`
	Current    int64      `json:"current"`
	Status     string     `json:"status"`
	UnlockedAt *time.Time `json:"unlocked_at,omitempty"`
}

// extensionContributor is one top contributor as the panel shows it: the
// display name (bitsgoals.Contributor.DisplayName, "Anonymous" for the
// anonymous pool), never a Twitch user id.
type extensionContributor struct {
	Name      string `json:"name"`
	Bits      int64  `json:"bits"`
	Anonymous bool   `json:"anonymous"`
}

// extensionGoalResponse is the body of GET /overlay/extension/goal. Goal is
// null when the channel has no goal to show; Top is then empty.
type extensionGoalResponse struct {
	Goal *extensionGoal         `json:"goal"`
	Top  []extensionContributor `json:"top"`
}

// newExtensionGoalResponse maps a GoalManager status to the viewer-facing body.
func newExtensionGoalResponse(st bitsgoals.StatusResponse) extensionGoalResponse {
	out := extensionGoalResponse{Top: []extensionContributor{}}
	if st.Goal == nil {
		return out
	}
	out.Goal = &extensionGoal{
		Title:      st.Goal.Title,
		Target:     st.Goal.Target,
		Current:    st.Goal.Current,
		Status:     st.Goal.Status,
		UnlockedAt: st.Goal.UnlockedAt,
	}
	for _, c := range st.Top {
		out.Top = append(out.Top, extensionContributor{Name: c.DisplayName(), Bits: c.Bits, Anonymous: c.Anonymous})
	}
	return out
}

// goalStatuser is the part of overlayrelay.GoalManager the panel endpoint uses.
type goalStatuser interface {
	Status(ctx context.Context, channelTwitchID string, now time.Time) (bitsgoals.StatusResponse, error)
}

// NewGetExtensionGoalEndpoint serves the Twitch Extension panel's read-only
// view of the channel's group Bits goal: the same answer as a bare !goal and
// the dashboard's GET /goal (the active goal and its top 3, else a goal that
// unlocked within overlayrelay.GoalStateUnlockedWindow, else none), trimmed
// to what a viewer sees.
//
// Authenticated by the viewer's Twitch Extension identity token
// (onAuthorized, "Authorization: Bearer"), signed with the extension secret
// like the Bits receipt endpoint. The channel is the token's channel_id and
// nothing else: the request carries no channel parameter, so a viewer can
// only read the goal of the channel whose panel they are looking at.
// Logged-out viewers' tokens carry the channel too and are accepted.
//
// Read-only and cached per channel (extensionGoalCacheTTL). Never posts to
// chat and never writes.
func NewGetExtensionGoalEndpoint(svc nivek.NivekService, relay overlayrelay.Service, registry *overlayrelay.Registry, ingestLocks *overlayrelay.KeyedMutex) echo.HandlerFunc {
	secret := func() ([]byte, error) {
		cfg, ok := svc.CustomConfig().(coreconfig.CoreAPIConfig)
		if !ok {
			return nil, errors.New("core-api config missing")
		}
		if !cfg.ExtensionEnabled() {
			return nil, errExtensionDisabled
		}
		return twitchext.DecodeSecret(cfg.OverlayExtensionSecret)
	}
	goals := overlayrelay.NewGoalManagerFor(svc, relay, registry, ingestLocks)
	return extensionGoalHandler(secret, goals, newExtensionGoalCache(time.Now), time.Now, svc.Logger())
}

func extensionGoalHandler(secret func() ([]byte, error), goals goalStatuser, cache *extensionGoalCache, now func() time.Time, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		key, err := secret()
		if errors.Is(err, errExtensionDisabled) {
			return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "extension not configured"})
		}
		if err != nil {
			// coreconfig.Validate guards the secret at boot; a bad one here is a
			// server misconfiguration, not a client error.
			logger.Errorf("[BitsGoal] extension secret: %v", err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}

		token := bearerToken(c.Request().Header.Get(echo.HeaderAuthorization))
		if token == "" {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}
		identity, err := twitchext.VerifyIdentity(token, key)
		if err != nil {
			logger.Warnf("[BitsGoal] extension identity verify failed: %v", err)
			return c.JSON(http.StatusForbidden, map[string]string{"error": "forbidden"})
		}
		channelID := identity.ChannelID

		if out, ok := cache.get(channelID); ok {
			return c.JSON(http.StatusOK, out)
		}

		ctx, cancel := context.WithTimeout(c.Request().Context(), extensionGoalTimeout)
		defer cancel()
		st, err := goals.Status(ctx, channelID, now())
		if errors.Is(err, bitsgoals.ErrInvalid) {
			// A signed token with a channel id nivek can't store: no goal.
			return c.JSON(http.StatusOK, newExtensionGoalResponse(bitsgoals.StatusResponse{}))
		}
		if err != nil {
			logger.Errorf("[BitsGoal] extension status %s: %v", channelID, err)
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
		out := newExtensionGoalResponse(st)
		cache.put(channelID, out)
		return c.JSON(http.StatusOK, out)
	}
}

// extensionGoalCache is a small per-channel TTL cache of panel answers.
type extensionGoalCache struct {
	now func() time.Time

	mu      sync.Mutex // guards entries
	entries map[string]extensionGoalEntry
}

type extensionGoalEntry struct {
	resp    extensionGoalResponse
	expires time.Time
}

func newExtensionGoalCache(now func() time.Time) *extensionGoalCache {
	return &extensionGoalCache{now: now, entries: make(map[string]extensionGoalEntry)}
}

func (c *extensionGoalCache) get(channelID string) (extensionGoalResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[channelID]
	if !ok || !c.now().Before(e.expires) {
		return extensionGoalResponse{}, false
	}
	return e.resp, true
}

func (c *extensionGoalCache) put(channelID string, resp extensionGoalResponse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= extensionGoalCacheMax {
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= extensionGoalCacheMax {
			c.entries = make(map[string]extensionGoalEntry)
		}
	}
	c.entries[channelID] = extensionGoalEntry{resp: resp, expires: now.Add(extensionGoalCacheTTL)}
}
