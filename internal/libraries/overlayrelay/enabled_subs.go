package overlayrelay

import (
	"sort"
	"sync"
)

// EnabledSubscriptions records, per broadcaster Twitch id, which overlay
// EventSub subscription types Twitch has confirmed for this app. The connect
// endpoint reports the set in the "ready" frame
// (ServerFrame.EnabledSubscriptionTypes), so an overlay can use another source
// for any kind nivek will not deliver (for example channel.follow after a 403
// because the broadcaster never granted moderator:read:followers).
//
// The set only ever claims what Twitch confirmed: a subscription listed with
// status "enabled", or a create Twitch accepted (2xx). A broadcaster with no
// entry (nothing reconciled yet, or the Twitch list failed) reports nothing,
// which an overlay must read as "not confirmed", never as "enabled".
//
// Every write bumps the broadcaster's version. A writer that read Twitch's
// subscription list without holding the broadcaster's subscription lock (the
// boot reconcile lists everything once) records the version before listing and
// seeds with SeedIfUnchanged, so a stale list can never overwrite a fresher
// result another writer recorded in between.
//
// Safe for concurrent use. In-process only, like Registry and KeyedMutex
// (single core-api).
type EnabledSubscriptions struct {
	mu sync.Mutex
	m  map[string]*enabledEntry
}

type enabledEntry struct {
	version uint64
	types   map[string]bool
}

// NewEnabledSubscriptions returns an empty tracker.
func NewEnabledSubscriptions() *EnabledSubscriptions {
	return &EnabledSubscriptions{m: make(map[string]*enabledEntry)}
}

// entry returns twitchID's entry, creating it. Callers hold e.mu.
func (e *EnabledSubscriptions) entry(twitchID string) *enabledEntry {
	ent, ok := e.m[twitchID]
	if !ok {
		ent = &enabledEntry{types: make(map[string]bool)}
		e.m[twitchID] = ent
	}
	return ent
}

// Set records one type as enabled or not for twitchID. A nil tracker or an
// empty id or type is a no-op.
func (e *EnabledSubscriptions) Set(twitchID, subType string, enabled bool) {
	if e == nil || twitchID == "" || subType == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ent := e.entry(twitchID)
	ent.version++
	if enabled {
		ent.types[subType] = true
	} else {
		delete(ent.types, subType)
	}
}

// Version returns twitchID's current version (0 when it has no entry). Pass it
// to SeedIfUnchanged.
func (e *EnabledSubscriptions) Version(twitchID string) uint64 {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if ent, ok := e.m[twitchID]; ok {
		return ent.version
	}
	return 0
}

// SeedIfUnchanged replaces twitchID's whole set with types (the enabled types
// a Twitch list showed for it), but only if nothing was written for twitchID
// since version was read. It reports whether the seed was applied. When it was
// not, a newer result is already recorded and the caller's list is stale for
// this broadcaster.
func (e *EnabledSubscriptions) SeedIfUnchanged(twitchID string, version uint64, types []string) bool {
	if e == nil || twitchID == "" {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ent := e.entry(twitchID)
	if ent.version != version {
		return false
	}
	ent.version++
	ent.types = make(map[string]bool, len(types))
	for _, t := range types {
		if t != "" {
			ent.types[t] = true
		}
	}
	return true
}

// Enabled returns twitchID's confirmed types, sorted. It is nil when none are
// confirmed or twitchID was never reconciled.
func (e *EnabledSubscriptions) Enabled(twitchID string) []string {
	if e == nil || twitchID == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ent, ok := e.m[twitchID]
	if !ok || len(ent.types) == 0 {
		return nil
	}
	out := make([]string, 0, len(ent.types))
	for t := range ent.types {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
