package overlayrelay

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

func TestEnabledSubscriptionsUnknownBroadcasterIsEmpty(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	if got := e.Enabled("111"); got != nil {
		t.Fatalf("unknown broadcaster = %v, want nil", got)
	}
	if got := e.Enabled(""); got != nil {
		t.Fatalf("empty id = %v, want nil", got)
	}
	if v := e.Version("111"); v != 0 {
		t.Fatalf("unknown version = %d, want 0", v)
	}

	var nilTracker *EnabledSubscriptions
	nilTracker.Set("111", SubTypeRaid, true) // must not panic
	if got := nilTracker.Enabled("111"); got != nil {
		t.Fatalf("nil tracker = %v, want nil", got)
	}
	if nilTracker.SeedIfUnchanged("111", 0, []string{SubTypeRaid}) {
		t.Fatal("nil tracker seed reported applied")
	}
}

func TestEnabledSubscriptionsSetAndSorted(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	e.Set("111", SubTypeRaid, true)
	e.Set("111", SubTypeRedemption, true)
	e.Set("111", SubTypeCheer, true)
	e.Set("111", SubTypeCheer, false)
	e.Set("", SubTypeFollow, true) // ignored
	e.Set("222", SubTypeFollow, true)

	want := []string{SubTypeRedemption, SubTypeRaid}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Enabled(111) = %v, want %v", got, want)
	}
	if got := e.Enabled("222"); !reflect.DeepEqual(got, []string{SubTypeFollow}) {
		t.Fatalf("Enabled(222) = %v", got)
	}

	// Clearing the last type reports nothing, not an empty list.
	e.Set("222", SubTypeFollow, false)
	if got := e.Enabled("222"); got != nil {
		t.Fatalf("all cleared = %v, want nil", got)
	}

	// The returned slice is a copy.
	got := e.Enabled("111")
	got[0] = "mutated"
	if e.Enabled("111")[0] != SubTypeRedemption {
		t.Fatal("Enabled returned the tracker's own storage")
	}
}

func TestEnabledSubscriptionsSeedIfUnchanged(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()

	v := e.Version("111")
	if !e.SeedIfUnchanged("111", v, []string{SubTypeCheer, SubTypeRaid}) {
		t.Fatal("seed on an unchanged version was not applied")
	}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, []string{SubTypeCheer, SubTypeRaid}) {
		t.Fatalf("after seed = %v", got)
	}

	// A seed replaces the whole set.
	v = e.Version("111")
	if !e.SeedIfUnchanged("111", v, []string{SubTypeFollow}) {
		t.Fatal("second seed not applied")
	}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, []string{SubTypeFollow}) {
		t.Fatalf("seed did not replace: %v", got)
	}

	// A write after the version was read wins over a stale list: the stale
	// list neither re-adds a type cleared since nor removes one added since.
	stale := e.Version("111")
	e.Set("111", SubTypeSubscribe, true)
	e.Set("111", SubTypeFollow, false)
	if e.SeedIfUnchanged("111", stale, []string{SubTypeFollow}) {
		t.Fatal("stale seed was applied")
	}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, []string{SubTypeSubscribe}) {
		t.Fatalf("stale seed changed the set: %v", got)
	}
}

// The boot reconcile reads the version, lists Twitch, then seeds. A write for
// one type while the list is in flight must not drop the other enabled types
// the list showed, and must not let the list undo that write.
func TestEnabledSubscriptionsStaleSeedMergesUnchangedTypes(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	var pushed []string
	e.OnChange(func(_ string, types []string) { pushed = append(pushed, fmt.Sprint(types)) })

	// Boot: version read before the list.
	v := e.Version("111")
	// While the list is in flight: follow verified, raid revoked.
	e.Set("111", SubTypeFollow, true)
	e.Set("111", SubTypeRaid, false)
	// The list (taken before those writes) shows cheer, raid and subscribe
	// enabled, and not follow.
	if e.SeedIfUnchanged("111", v, []string{SubTypeCheer, SubTypeRaid, SubTypeSubscribe}) {
		t.Fatal("stale seed reported as applied")
	}
	want := []string{SubTypeCheer, SubTypeFollow, SubTypeSubscribe}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, want) {
		t.Fatalf("after stale seed = %v, want %v (raid revoked after the list must stay off)", got, want)
	}
	if last := pushed[len(pushed)-1]; last != fmt.Sprint(want) {
		t.Fatalf("last push %s, want %v", last, want)
	}

	// A newer full seed after the version was read wins for every type.
	v = e.Version("111")
	e.SeedIfUnchanged("111", e.Version("111"), []string{SubTypeFollow})
	n := len(pushed)
	e.SeedIfUnchanged("111", v, []string{SubTypeCheer, SubTypeSubscribe})
	if got := e.Enabled("111"); !reflect.DeepEqual(got, []string{SubTypeFollow}) {
		t.Fatalf("stale list overrode a newer seed: %v", got)
	}
	if len(pushed) != n {
		t.Fatalf("merge with nothing to add pushed %v", pushed[n:])
	}
}

// Concurrent writers and readers across broadcasters; run with -race.
func TestEnabledSubscriptionsConcurrent(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	types := []string{SubTypeCheer, SubTypeRedemption, SubTypePowerUp, SubTypeFollow, SubTypeSubscribe, SubTypeSubGift, SubTypeResub, SubTypeRaid}

	var wg sync.WaitGroup
	for b := 0; b < 8; b++ {
		id := fmt.Sprint(100 + b)
		for _, subType := range types {
			wg.Add(3)
			go func(subType string) {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					e.Set(id, subType, i%2 == 0)
				}
				e.Set(id, subType, true)
			}(subType)
			go func() {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					_ = e.Enabled(id)
				}
			}()
			go func() {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					// A seed with an old version never applies once writes
					// have started; one with the current version may.
					e.SeedIfUnchanged(id, e.Version(id), nil)
				}
			}()
		}
	}
	wg.Wait()

	// Seeds above may have cleared the set at any point, so only check the
	// invariants: sorted, no duplicates, only known types.
	known := make(map[string]bool)
	for _, t := range types {
		known[t] = true
	}
	for b := 0; b < 8; b++ {
		got := e.Enabled(fmt.Sprint(100 + b))
		for i, typ := range got {
			if !known[typ] || (i > 0 && got[i-1] >= typ) {
				t.Fatalf("broadcaster %d: bad set %v", 100+b, got)
			}
		}
	}
}

func TestReadyFrameJSON(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		types []string
		known bool
		want  string
	}{
		"confirmed, sorted": {
			[]string{SubTypeRaid, SubTypeRedemption}, true,
			`{"type":"ready","enabled_subscription_types":["channel.channel_points_custom_reward_redemption.add","channel.raid"]}`,
		},
		// Known but nothing confirmed: present and empty, so the overlay
		// knows the (empty) set is authoritative.
		"known, none confirmed (nil)":   {nil, true, `{"type":"ready","enabled_subscription_types":[]}`},
		"known, none confirmed (empty)": {[]string{}, true, `{"type":"ready","enabled_subscription_types":[]}`},
		// Unknown: the field is omitted, so the frame is exactly what older
		// overlays already parse.
		"unknown": {[]string{SubTypeRaid}, false, `{"type":"ready"}`},
	} {
		raw, err := json.Marshal(ReadyFrame(BroadcasterIdentity{}, tc.types, tc.known))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: ready frame = %s\nwant %s", name, raw, tc.want)
		}
	}

	// Other frames never carry it.
	raw, err := json.Marshal(ServerFrame{Type: MsgPong})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"type":"pong"}` {
		t.Fatalf("pong frame = %s", raw)
	}
}

// The subscriptions frame always carries enabled_subscription_types (sorted, [] when
// empty) and nothing else: no seq, no id, no event.
func TestSubscriptionsFrameJSON(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		types []string
		want  string
	}{
		"sorted": {
			[]string{SubTypeRaid, SubTypeFollow, SubTypeCheer},
			`{"type":"subscriptions","enabled_subscription_types":["channel.cheer","channel.follow","channel.raid"]}`,
		},
		"nil is an empty list":   {nil, `{"type":"subscriptions","enabled_subscription_types":[]}`},
		"empty is an empty list": {[]string{}, `{"type":"subscriptions","enabled_subscription_types":[]}`},
	} {
		frame := SubscriptionsFrame(tc.types)
		if frame.Type != MsgSubscriptions || frame.Event != nil || frame.EnabledSubscriptionTypes == nil || *frame.EnabledSubscriptionTypes == nil {
			t.Fatalf("%s: frame = %+v", name, frame)
		}
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: frame = %s\nwant %s", name, raw, tc.want)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"seq", "id", "event"} {
			if _, ok := fields[banned]; ok {
				t.Errorf("%s: frame carries %q: %s", name, banned, raw)
			}
		}
	}

	// The frame holds its own sorted copy: the caller's slice is untouched.
	in := []string{SubTypeRaid, SubTypeCheer}
	frame := SubscriptionsFrame(in)
	(*frame.EnabledSubscriptionTypes)[0] = "mutated"
	if in[0] != SubTypeRaid || in[1] != SubTypeCheer {
		t.Fatalf("caller slice changed: %v", in)
	}
}

func TestEnabledSubscriptionsKnown(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	if types, known := e.Known("111"); known || types != nil {
		t.Fatalf("unknown = (%v, %v)", types, known)
	}
	e.Set("111", SubTypeRaid, true)
	e.Set("111", SubTypeCheer, true)
	if types, known := e.Known("111"); !known || !reflect.DeepEqual(types, []string{SubTypeCheer, SubTypeRaid}) {
		t.Fatalf("known = (%v, %v)", types, known)
	}
	// Known and empty is not nil.
	e.SeedIfUnchanged("222", e.Version("222"), nil)
	if types, known := e.Known("222"); !known || types == nil || len(types) != 0 {
		t.Fatalf("known empty = (%#v, %v)", types, known)
	}
	var nilTracker *EnabledSubscriptions
	if _, known := nilTracker.Known("111"); known {
		t.Fatal("nil tracker reported known")
	}
	nilTracker.OnChange(func(string, []string) {}) // must not panic
}

type change struct {
	id    string
	types string
}

// recorder collects OnChange calls.
type recorder struct {
	mu    sync.Mutex
	calls []change
}

func (r *recorder) fn(id string, types []string) {
	if types == nil {
		panic("OnChange got a nil slice")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, change{id, fmt.Sprint(types)})
}

func (r *recorder) take() []change {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// OnChange fires only when the set changes or a broadcaster becomes known.
func TestEnabledSubscriptionsOnChangeOnlyOnChange(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	rec := &recorder{}
	e.OnChange(rec.fn)

	expect := func(step string, want ...change) {
		t.Helper()
		if got := rec.take(); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Fatalf("%s: calls = %v, want %v", step, got, want)
		}
	}

	e.Set("111", SubTypeRaid, true)
	expect("first add", change{"111", "[channel.raid]"})
	e.Set("111", SubTypeRaid, true)
	expect("same add again")
	e.Set("111", SubTypeCheer, true)
	expect("second type", change{"111", "[channel.cheer channel.raid]"})
	e.Set("111", SubTypeFollow, false)
	expect("clear a type that was never set")
	e.Set("111", SubTypeCheer, false)
	expect("clear", change{"111", "[channel.raid]"})

	// Unknown -> known, even with nothing confirmed.
	e.Set("222", SubTypeFollow, false)
	expect("unknown to known by a clear", change{"222", "[]"})
	e.SeedIfUnchanged("333", e.Version("333"), nil)
	expect("unknown to known by an empty seed", change{"333", "[]"})

	// A seed equal to the current set (in any order) is no change.
	e.SeedIfUnchanged("111", e.Version("111"), []string{SubTypeRaid})
	expect("same seed")
	e.SeedIfUnchanged("111", e.Version("111"), []string{SubTypeRaid, SubTypeCheer})
	expect("different seed", change{"111", "[channel.cheer channel.raid]"})

	// A stale seed is not applied and calls nothing.
	stale := e.Version("111")
	e.Set("111", SubTypeFollow, true)
	expect("set", change{"111", "[channel.cheer channel.follow channel.raid]"})
	e.SeedIfUnchanged("111", stale, nil)
	expect("stale seed")

	// Ignored writes call nothing; removing the hook stops calls.
	e.Set("", SubTypeRaid, true)
	e.Set("111", "", true)
	expect("ignored writes")
	e.OnChange(nil)
	e.Set("111", SubTypeResub, true)
	expect("hook removed")
}

// Concurrent writers with the hook set: calls arrive in write order, so the
// last call for a broadcaster always equals the final set. Run with -race.
func TestEnabledSubscriptionsOnChangeLastCallIsLatest(t *testing.T) {
	t.Parallel()
	e := NewEnabledSubscriptions()
	var mu sync.Mutex
	last := make(map[string]string)
	e.OnChange(func(id string, types []string) {
		mu.Lock()
		defer mu.Unlock()
		last[id] = fmt.Sprint(types)
	})
	types := []string{SubTypeCheer, SubTypeFollow, SubTypeRaid, SubTypeResub}
	var wg sync.WaitGroup
	for b := 0; b < 4; b++ {
		id := fmt.Sprint(100 + b)
		for i, subType := range types {
			wg.Add(1)
			go func(i int, subType string) {
				defer wg.Done()
				for n := 0; n < 100; n++ {
					e.Set(id, subType, (n+i)%3 != 0)
					if n%10 == 0 {
						e.SeedIfUnchanged(id, e.Version(id), []string{subType})
					}
				}
			}(i, subType)
		}
	}
	wg.Wait()
	for b := 0; b < 4; b++ {
		id := fmt.Sprint(100 + b)
		types, _ := e.Known(id)
		mu.Lock()
		got := last[id]
		mu.Unlock()
		if got != fmt.Sprint(types) {
			t.Fatalf("broadcaster %s: last pushed %s, final set %v", id, got, types)
		}
	}
}

func TestSubscriptionOwner(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body, wantType, wantID string
	}{
		"follow": {
			`{"subscription":{"type":"channel.follow","status":"authorization_revoked","condition":{"broadcaster_user_id":"111","moderator_user_id":"111"}}}`,
			SubTypeFollow, "111",
		},
		"incoming raid": {
			`{"subscription":{"type":"channel.raid","status":"authorization_revoked","condition":{"to_broadcaster_user_id":"222"}}}`,
			SubTypeRaid, "222",
		},
		"verification": {
			`{"challenge":"abc","subscription":{"type":"channel.cheer","status":"webhook_callback_verification_pending","condition":{"broadcaster_user_id":"333"}}}`,
			SubTypeCheer, "333",
		},
		"outgoing raid names no broadcaster": {
			`{"subscription":{"type":"channel.raid","condition":{"from_broadcaster_user_id":"444"}}}`,
			SubTypeRaid, "",
		},
	} {
		gotType, gotID, err := SubscriptionOwner([]byte(tc.body))
		if err != nil || gotType != tc.wantType || gotID != tc.wantID {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q)", name, gotType, gotID, err, tc.wantType, tc.wantID)
		}
	}
	if _, _, err := SubscriptionOwner([]byte(`{`)); err == nil {
		t.Error("malformed body: want error")
	}
}
