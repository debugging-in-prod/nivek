package bitsgoals

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateAddRequest(t *testing.T) {
	t.Parallel()
	ok := AddRequest{ChannelTwitchID: "9", Bits: 100, MessageID: "msg-1"}
	if err := ValidateAddRequest(ok); err != nil {
		t.Fatalf("valid request: %v", err)
	}
	maxOK := ok
	maxOK.Bits = MaxManualAdd
	if err := ValidateAddRequest(maxOK); err != nil {
		t.Fatalf("cap itself must be allowed: %v", err)
	}
	longID := strings.Repeat("m", MaxSourceEventIDLen-len(ManualSourcePrefix)-1)
	if err := ValidateAddRequest(AddRequest{ChannelTwitchID: "9", Bits: 1, MessageID: longID}); err != nil {
		t.Fatalf("longest message id: %v", err)
	}
	for name, req := range map[string]AddRequest{
		"no channel":      {Bits: 1, MessageID: "m"},
		"long channel":    {ChannelTwitchID: strings.Repeat("9", MaxIDLen+1), Bits: 1, MessageID: "m"},
		"zero":            {ChannelTwitchID: "9", Bits: 0, MessageID: "m"},
		"negative":        {ChannelTwitchID: "9", Bits: -1, MessageID: "m"},
		"over the cap":    {ChannelTwitchID: "9", Bits: MaxManualAdd + 1, MessageID: "m"},
		"no message id":   {ChannelTwitchID: "9", Bits: 1},
		"blank id":        {ChannelTwitchID: "9", Bits: 1, MessageID: "  "},
		"padded id":       {ChannelTwitchID: "9", Bits: 1, MessageID: " m"},
		"too long id":     {ChannelTwitchID: "9", Bits: 1, MessageID: longID + "m"},
		"everything zero": {},
	} {
		if err := ValidateAddRequest(req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if MaxManualAdd != MaxTarget {
		t.Fatalf("MaxManualAdd = %d, want MaxTarget %d (documented cap)", MaxManualAdd, MaxTarget)
	}
}

func TestAddManual(t *testing.T) {
	t.Parallel()
	active := Goal{ID: 7, Status: StatusActive, Target: 1000}
	req := AddRequest{ChannelTwitchID: "ch", Bits: 250, MessageID: "msg-1"}

	t.Run("counts a marked contribution toward the active goal", func(t *testing.T) {
		t.Parallel()
		after := active
		after.Current = 250
		tx := &fakeTx{active: active, found: true, addResult: AddResult{Goal: after, Counted: true}}
		res, err := AddManual(tx, req)
		if err != nil || !res.Counted || res.Goal.Current != 250 {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		want := Contribution{GoalID: 7, SourceEventID: "manual:msg-1", ChatterTwitchID: ManualChatterID,
			ChatterLogin: "", Bits: 250, Source: ManualSource}
		if len(tx.adds) != 1 || tx.adds[0] != want {
			t.Fatalf("adds = %+v, want %+v", tx.adds, want)
		}
		// The stored source must satisfy the bits_goal_contribution CHECK.
		if !ValidSource(tx.adds[0].Source) || validateContribution(tx.adds[0]) != nil {
			t.Fatalf("contribution not storable: %+v", tx.adds[0])
		}
	})

	t.Run("no active goal is ErrNoActiveGoal and writes nothing", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTx{}
		if _, err := AddManual(tx, req); !errors.Is(err, ErrNoActiveGoal) {
			t.Fatalf("err = %v", err)
		}
		if len(tx.adds) != 0 {
			t.Fatalf("adds = %+v", tx.adds)
		}
		if len(tx.countedKeys) != 1 || tx.countedKeys[0] != "manual:msg-1" {
			t.Fatalf("counted lookups = %v", tx.countedKeys)
		}
	})

	t.Run("goal ended before the row lock is ErrNoActiveGoal", func(t *testing.T) {
		t.Parallel()
		ended := active
		ended.Status = StatusUnlocked
		tx := &fakeTx{active: active, found: true, addResult: AddResult{Goal: ended}}
		if _, err := AddManual(tx, req); !errors.Is(err, ErrNoActiveGoal) {
			t.Fatalf("err = %v", err)
		}
		if len(tx.countedKeys) != 1 {
			t.Fatalf("counted lookups = %v", tx.countedKeys)
		}
	})

	t.Run("replay after the goal unlocked or was cancelled is not counted, not an error", func(t *testing.T) {
		t.Parallel()
		for _, status := range []string{StatusUnlocked, StatusCancelled} {
			ended := active
			ended.Status, ended.Current = status, 400
			// No active goal at all.
			tx := &fakeTx{counted: ended, countedFound: true}
			res, err := AddManual(tx, req)
			if err != nil || res.Counted || res.JustUnlocked || res.Goal != ended || len(tx.adds) != 0 {
				t.Fatalf("%s, no active goal: res=%+v err=%v adds=%d", status, res, err, len(tx.adds))
			}
			// The goal ended between the lookup and the row lock.
			tx = &fakeTx{active: active, found: true, addResult: AddResult{Goal: ended}, counted: ended, countedFound: true}
			res, err = AddManual(tx, req)
			if err != nil || res.Counted || res.JustUnlocked || res.Goal != ended {
				t.Fatalf("%s, ended before lock: res=%+v err=%v", status, res, err)
			}
		}
	})

	t.Run("a counted-goal lookup error is returned", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		if _, err := AddManual(&fakeTx{countedErr: boom}, req); !errors.Is(err, boom) || errors.Is(err, ErrNoActiveGoal) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a replayed message is not counted, not an error", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTx{active: active, found: true, addResult: AddResult{Goal: active}}
		res, err := AddManual(tx, req)
		if err != nil || res.Counted || res.Goal.ID != 7 {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("invalid input never reaches the store", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTx{active: active, found: true}
		bad := req
		bad.Bits = 0
		if _, err := AddManual(tx, bad); !errors.Is(err, ErrInvalid) || tx.gets != 0 || len(tx.adds) != 0 {
			t.Fatalf("err=%v gets=%d adds=%d", err, tx.gets, len(tx.adds))
		}
	})

	t.Run("store errors are returned", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		if _, err := AddManual(&fakeTx{getErr: boom}, req); !errors.Is(err, boom) {
			t.Fatalf("get err = %v", err)
		}
		if _, err := AddManual(&fakeTx{active: active, found: true, addErr: boom}, req); !errors.Is(err, boom) {
			t.Fatalf("add err = %v", err)
		}
	})
}

// TestManualChatterIDIsNeverATwitchUser: Twitch user ids are numeric, so the
// reserved ids cannot collide with a real chatter, nor with each other.
func TestManualChatterIDIsNeverATwitchUser(t *testing.T) {
	t.Parallel()
	if strings.Trim(ManualChatterID, "0123456789") == "" || ManualChatterID == AnonymousChatterID {
		t.Fatalf("ManualChatterID %q could collide", ManualChatterID)
	}
	if strings.HasPrefix(ManualSourceEventID("x"), SourceEventID(ManualSource, "")) {
		t.Fatal("manual source event ids must not share the real-Bits namespace")
	}
}
