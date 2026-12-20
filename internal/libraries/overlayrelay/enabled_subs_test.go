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

	// A write after the version was read wins over a stale list.
	stale := e.Version("111")
	e.Set("111", SubTypeSubscribe, true)
	if e.SeedIfUnchanged("111", stale, []string{SubTypeCheer}) {
		t.Fatal("stale seed was applied")
	}
	if got := e.Enabled("111"); !reflect.DeepEqual(got, []string{SubTypeFollow, SubTypeSubscribe}) {
		t.Fatalf("stale seed changed the set: %v", got)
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
	frame := ServerFrame{Type: MsgReady, EnabledSubscriptionTypes: []string{SubTypeRedemption, SubTypeRaid}}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"ready","enabled_subscription_types":["channel.channel_points_custom_reward_redemption.add","channel.raid"]}`
	if string(raw) != want {
		t.Fatalf("ready frame = %s\nwant          %s", raw, want)
	}

	// None confirmed: the field is omitted, so the frame is exactly what
	// older overlays already parse.
	for _, empty := range [][]string{nil, {}} {
		raw, err := json.Marshal(ServerFrame{Type: MsgReady, EnabledSubscriptionTypes: empty})
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != `{"type":"ready"}` {
			t.Fatalf("empty ready frame = %s", raw)
		}
	}

	// Event frames never carry it.
	raw, err = json.Marshal(ServerFrame{Type: MsgPong})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"type":"pong"}` {
		t.Fatalf("pong frame = %s", raw)
	}
}

func TestRevokedSubscription(t *testing.T) {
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
	} {
		gotType, gotID, err := RevokedSubscription([]byte(tc.body))
		if err != nil || gotType != tc.wantType || gotID != tc.wantID {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q)", name, gotType, gotID, err, tc.wantType, tc.wantID)
		}
	}
	if _, _, err := RevokedSubscription([]byte(`{`)); err == nil {
		t.Error("malformed body: want error")
	}
}
