package bitsgoals

import (
	"errors"
	"testing"
)

// fakeTx records what CountBits asks the store to do.
type fakeTx struct {
	active    Goal
	found     bool
	getErr    error
	addErr    error
	addResult AddResult
	gets      int
	adds      []Contribution
	// counted, countedFound and countedErr are CountedGoal's canned answer;
	// countedKeys records the keys it was asked about.
	counted      Goal
	countedFound bool
	countedErr   error
	countedKeys  []string
	// off is the channel's Bits goal switch being off.
	off        bool
	enabledErr error
}

func (f *fakeTx) Enabled(string) (bool, error) { return !f.off, f.enabledErr }

func (f *fakeTx) CountedGoal(_, sourceEventID string) (Goal, bool, error) {
	f.countedKeys = append(f.countedKeys, sourceEventID)
	return f.counted, f.countedFound, f.countedErr
}

func (f *fakeTx) GetActive(string) (Goal, bool, error) {
	f.gets++
	return f.active, f.found, f.getErr
}

func (f *fakeTx) AddContribution(c Contribution) (AddResult, error) {
	f.adds = append(f.adds, c)
	return f.addResult, f.addErr
}

func (f *fakeTx) TopContributor(int64) (Contributor, bool, error) { return Contributor{}, false, nil }

func TestCountBits(t *testing.T) {
	active := Goal{ID: 7, Status: StatusActive, Target: 1000}
	cheer := BitsEvent{Source: SourceCheer, EventID: "msg-1", ChatterTwitchID: "42", ChatterLogin: "alice", Bits: 100}

	t.Run("counts toward the active goal with a namespaced id", func(t *testing.T) {
		tx := &fakeTx{active: active, found: true, addResult: AddResult{Counted: true}}
		res, err := CountBits(tx, "ch", cheer)
		if err != nil || !res.Counted {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		want := Contribution{GoalID: 7, SourceEventID: "cheer:msg-1", ChatterTwitchID: "42", ChatterLogin: "alice", Bits: 100, Source: SourceCheer}
		if len(tx.adds) != 1 || tx.adds[0] != want {
			t.Fatalf("adds = %+v, want %+v", tx.adds, want)
		}
	})

	t.Run("no active goal is a no-op", func(t *testing.T) {
		tx := &fakeTx{}
		res, err := CountBits(tx, "ch", cheer)
		if err != nil || res.Counted || len(tx.adds) != 0 {
			t.Fatalf("res=%+v err=%v adds=%d", res, err, len(tx.adds))
		}
	})

	t.Run("a switched off goal keeps its progress and counts nothing", func(t *testing.T) {
		tx := &fakeTx{active: active, found: true, off: true}
		res, err := CountBits(tx, "ch", cheer)
		if err != nil || res.Counted || len(tx.adds) != 0 {
			t.Fatalf("res=%+v err=%v adds=%d", res, err, len(tx.adds))
		}
	})

	t.Run("bits <= 0 is skipped without touching the store", func(t *testing.T) {
		for _, bits := range []int64{0, -5} {
			tx := &fakeTx{active: active, found: true}
			ev := cheer
			ev.Bits = bits
			res, err := CountBits(tx, "ch", ev)
			if err != nil || res.Counted || tx.gets != 0 || len(tx.adds) != 0 {
				t.Fatalf("bits=%d: res=%+v err=%v gets=%d adds=%d", bits, res, err, tx.gets, len(tx.adds))
			}
		}
	})

	t.Run("anonymous counts under the anonymous chatter id", func(t *testing.T) {
		tx := &fakeTx{active: active, found: true, addResult: AddResult{Counted: true}}
		ev := cheer
		ev.ChatterTwitchID, ev.ChatterLogin = "", "ignored"
		if _, err := CountBits(tx, "ch", ev); err != nil {
			t.Fatal(err)
		}
		if len(tx.adds) != 1 || tx.adds[0].ChatterTwitchID != AnonymousChatterID || tx.adds[0].ChatterLogin != "" {
			t.Fatalf("adds = %+v", tx.adds)
		}
	})

	t.Run("each source gets its own namespace", func(t *testing.T) {
		for _, src := range []string{SourceCheer, SourcePowerUp, SourceExtension} {
			tx := &fakeTx{active: active, found: true}
			ev := cheer
			ev.Source = src
			if _, err := CountBits(tx, "ch", ev); err != nil {
				t.Fatal(err)
			}
			if got := tx.adds[0].SourceEventID; got != src+":msg-1" || tx.adds[0].Source != src {
				t.Fatalf("source %s: contribution = %+v", src, tx.adds[0])
			}
		}
	})

	t.Run("missing event id is invalid", func(t *testing.T) {
		ev := cheer
		ev.EventID = " "
		if _, err := CountBits(&fakeTx{active: active, found: true}, "ch", ev); !errors.Is(err, ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
	})

	t.Run("store errors are returned", func(t *testing.T) {
		boom := errors.New("boom")
		if _, err := CountBits(&fakeTx{getErr: boom}, "ch", cheer); !errors.Is(err, boom) {
			t.Fatalf("get error: %v", err)
		}
		if _, err := CountBits(&fakeTx{active: active, found: true, enabledErr: boom}, "ch", cheer); !errors.Is(err, boom) {
			t.Fatalf("switch error: %v", err)
		}
		if _, err := CountBits(&fakeTx{active: active, found: true, addErr: boom}, "ch", cheer); !errors.Is(err, boom) {
			t.Fatalf("add error: %v", err)
		}
	})
}
