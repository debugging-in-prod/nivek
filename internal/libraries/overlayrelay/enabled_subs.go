package overlayrelay

import (
	"sort"
	"sync"
)

// EnabledSubscriptions records, per broadcaster Twitch id, which overlay
// EventSub subscription types Twitch has confirmed for this app. The connect
// endpoint reports the set in the "ready" frame (ServerFrame.EnabledSubscriptionTypes),
// and every later change is pushed to the broadcaster's connected overlay as a
// "subscriptions" frame (OnChange, Registry.PushSubscriptions), so an overlay
// can use another source for any kind nivek will not deliver (for example
// channel.follow after a 403 because the broadcaster never granted
// moderator:read:followers).
//
// The set only ever claims what Twitch confirmed: a subscription listed with
// status "enabled", a webhook_callback_verification nivek answered, or a
// notification that arrived for it. A create Twitch accepted (202) is not
// enough: the subscription is still webhook_callback_verification_pending. A
// broadcaster with no entry (nothing recorded yet, or the Twitch list failed)
// is unknown, which an overlay must read as "not confirmed", never as
// "enabled".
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
	mu       sync.Mutex
	m        map[string]*enabledEntry
	onChange func(twitchID string, types []string)
}

type enabledEntry struct {
	version uint64
	types   map[string]bool
	// written holds, per type, the version of the last Set for it, and
	// seededAt the version of the last applied seed (which writes every
	// type). SeedIfUnchanged uses them to tell which types changed after a
	// stale list's version was read.
	written  map[string]uint64
	seededAt uint64
}

// changedSince reports whether subType was written after version.
func (ent *enabledEntry) changedSince(subType string, version uint64) bool {
	return ent.seededAt > version || ent.written[subType] > version
}

// NewEnabledSubscriptions returns an empty tracker.
func NewEnabledSubscriptions() *EnabledSubscriptions {
	return &EnabledSubscriptions{m: make(map[string]*enabledEntry)}
}

// OnChange registers fn to run whenever a broadcaster's set changes: a type is
// added or removed, a seed replaces the set with a different one, or a
// broadcaster with no entry gets one (unknown becomes known, even if empty).
// A write that leaves the set as it was calls nothing. fn receives the new
// set, sorted and never nil (empty when nothing is confirmed).
//
// fn runs while the tracker's lock is held, so calls arrive in the order the
// writes happened and the last call always carries the latest set. fn must
// therefore be quick, must not block and must not call back into the tracker;
// Registry.PushSubscriptions (a non-blocking channel send) is the intended
// fn. A later call replaces fn; nil removes it. A nil tracker is a no-op.
func (e *EnabledSubscriptions) OnChange(fn func(twitchID string, types []string)) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onChange = fn
}

// notify reports ent's set for twitchID to the OnChange hook. Callers hold
// e.mu.
func (e *EnabledSubscriptions) notify(twitchID string, ent *enabledEntry) {
	if e.onChange != nil {
		e.onChange(twitchID, sortedTypes(ent.types))
	}
}

// sortedTypes returns the keys of types, sorted and never nil.
func sortedTypes(types map[string]bool) []string {
	out := make([]string, 0, len(types))
	for t := range types {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// entry returns twitchID's entry, creating it. Callers hold e.mu.
func (e *EnabledSubscriptions) entry(twitchID string) *enabledEntry {
	ent, ok := e.m[twitchID]
	if !ok {
		ent = &enabledEntry{types: make(map[string]bool), written: make(map[string]uint64)}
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
	_, known := e.m[twitchID]
	ent := e.entry(twitchID)
	ent.version++
	ent.written[subType] = ent.version
	if ent.types[subType] == enabled && known {
		return
	}
	if enabled {
		ent.types[subType] = true
	} else {
		delete(ent.types, subType)
	}
	e.notify(twitchID, ent)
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
// since version was read. It reports whether the seed was applied.
//
// When it was not, a newer result is already recorded and the caller's list is
// stale for this broadcaster, but only for the types written since: each
// listed type that was not written after version was read is still merged in
// as enabled, so a write for one type in flight doesn't leave the broadcaster's
// other enabled types unlisted. A type written since (a revocation, a failed
// create, a newer seed) keeps its newer value, and nothing is removed.
func (e *EnabledSubscriptions) SeedIfUnchanged(twitchID string, version uint64, types []string) bool {
	if e == nil || twitchID == "" {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, known := e.m[twitchID]
	ent := e.entry(twitchID)
	if ent.version != version {
		e.mergeUnchanged(twitchID, ent, version, types)
		return false
	}
	ent.version++
	ent.seededAt = ent.version
	seeded := make(map[string]bool, len(types))
	for _, t := range types {
		if t != "" {
			seeded[t] = true
		}
	}
	changed := !known || !sameTypes(ent.types, seeded)
	ent.types = seeded
	if changed {
		e.notify(twitchID, ent)
	}
	return true
}

// mergeUnchanged adds to ent each of types not already enabled and not written
// after version (see SeedIfUnchanged). Callers hold e.mu.
func (e *EnabledSubscriptions) mergeUnchanged(twitchID string, ent *enabledEntry, version uint64, types []string) {
	var added []string
	for _, t := range types {
		if t != "" && !ent.types[t] && !ent.changedSince(t, version) {
			added = append(added, t)
		}
	}
	if len(added) == 0 {
		return
	}
	ent.version++
	for _, t := range added {
		ent.types[t] = true
		ent.written[t] = ent.version
	}
	e.notify(twitchID, ent)
}

// sameTypes reports whether a and b hold the same types.
func sameTypes(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for t := range a {
		if !b[t] {
			return false
		}
	}
	return true
}

// Known returns twitchID's confirmed types, sorted and never nil, and whether
// twitchID has an entry at all. known false (nothing recorded for the
// broadcaster yet) means the set is not authoritative; known true with an
// empty set means nivek confirms none. The connect endpoint uses it for the
// ready frame.
func (e *EnabledSubscriptions) Known(twitchID string) (types []string, known bool) {
	if e == nil || twitchID == "" {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	ent, ok := e.m[twitchID]
	if !ok {
		return nil, false
	}
	return sortedTypes(ent.types), true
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
	return sortedTypes(ent.types)
}
