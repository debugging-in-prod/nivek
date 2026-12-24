package activity

import (
	"context"
	"errors"
	"testing"
)

// memStore is an in-memory Store. seeded lists the global commands that exist.
type memStore struct {
	seeded    map[string]bool
	overrides map[string]map[string]bool // channel -> trigger -> enabled
	autoShout map[string]bool
	err       error
}

func newMemStore() *memStore {
	return &memStore{
		seeded:    map[string]bool{"!dad": true, "!fish": true, "!stalk": true, "!goal": true},
		overrides: map[string]map[string]bool{},
		autoShout: map[string]bool{},
	}
}

func (m *memStore) AutoShoutEnabled(_ context.Context, ch string) (bool, error) {
	enabled, ok := m.autoShout[ch]
	return !ok || enabled, m.err
}

func (m *memStore) SetAutoShoutEnabled(_ context.Context, ch string, enabled bool) error {
	m.autoShout[ch] = enabled
	return m.err
}

func (m *memStore) CommandOverrides(_ context.Context, ch string) (map[string]bool, error) {
	return m.overrides[ch], m.err
}

func (m *memStore) SetCommandEnabled(_ context.Context, ch, trigger string, enabled bool) (bool, error) {
	if m.err != nil || !m.seeded[trigger] {
		return false, m.err
	}
	if m.overrides[ch] == nil {
		m.overrides[ch] = map[string]bool{}
	}
	m.overrides[ch][trigger] = enabled
	return true, nil
}

var allKeys = []Key{AutoShout, Dad, Fishing, Stalk, BitsGoal}

func TestListDefaultsToEverythingOn(t *testing.T) {
	states, err := NewServiceWithStore(newMemStore()).List(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != len(allKeys) {
		t.Fatalf("states = %v, want all of %v", states, allKeys)
	}
	for _, key := range allKeys {
		if on, ok := states[key]; !ok || !on {
			t.Errorf("%s = %v (present %v), want on", key, on, ok)
		}
	}
}

func TestSetPersistsOneActivityInOneChannel(t *testing.T) {
	ctx := context.Background()
	for _, key := range allKeys {
		t.Run(string(key), func(t *testing.T) {
			svc := NewServiceWithStore(newMemStore())
			if err := svc.Set(ctx, "1", key, false); err != nil {
				t.Fatal(err)
			}
			mine, _ := svc.List(ctx, "1")
			for _, k := range allKeys {
				if want := k != key; mine[k] != want {
					t.Errorf("%s = %v, want %v", k, mine[k], want)
				}
			}
			if other, _ := svc.List(ctx, "2"); !other[key] {
				t.Error("switching off one channel changed another")
			}
			if err := svc.Set(ctx, "1", key, true); err != nil {
				t.Fatal(err)
			}
			if mine, _ = svc.List(ctx, "1"); !mine[key] {
				t.Error("still off after switching back on")
			}
		})
	}
}

func TestSetErrors(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	delete(store.seeded, "!goal")
	svc := NewServiceWithStore(store)
	if err := svc.Set(ctx, "1", "nope", false); !errors.Is(err, ErrUnknown) {
		t.Errorf("unknown key: %v", err)
	}
	if err := svc.Set(ctx, "1", BitsGoal, false); !errors.Is(err, ErrUnavailable) {
		t.Errorf("unseeded command: %v", err)
	}
	store.err = errors.New("boom")
	if err := svc.Set(ctx, "1", Dad, false); !errors.Is(err, store.err) {
		t.Errorf("store error: %v", err)
	}
	if _, err := svc.List(ctx, "1"); !errors.Is(err, store.err) {
		t.Errorf("list store error: %v", err)
	}
}

func TestStatesEnabledTreatsUnknownAsOn(t *testing.T) {
	if !States(nil).Enabled(Dad) || !(States{Fishing: false}).Enabled(Dad) || (States{Dad: false}).Enabled(Dad) {
		t.Fatal("only an explicit false is off")
	}
}

func TestTriggersRoundTrip(t *testing.T) {
	for key, trigger := range commandTriggers {
		if got, ok := KeyForTrigger(trigger); !ok || got != key {
			t.Errorf("KeyForTrigger(%s) = %s, %v", trigger, got, ok)
		}
	}
	if _, ok := KeyForTrigger("!bread"); ok {
		t.Error("!bread has no activity switch")
	}
	if _, ok := Trigger(AutoShout); ok {
		t.Error("AutoShout has no command")
	}
}
