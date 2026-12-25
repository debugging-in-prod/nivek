package overlayrelay

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func validActivity() ActivityRequest {
	return ActivityRequest{ChannelTwitchID: "111", ActivityPayload: ActivityPayload{
		Level: 0.42, MsgsPerMin: 8.4, Target: 20, Live: true,
	}}
}

// The exact JSON is the contract in docs/OVERLAY_RELAY.md.
func TestActivityFrameWireContract(t *testing.T) {
	t.Parallel()
	offline := ActivityRequest{ChannelTwitchID: "111", ActivityPayload: ActivityPayload{Target: 20}}
	for name, tc := range map[string]struct {
		req  ActivityRequest
		want string
	}{
		"live":    {validActivity(), `{"type":"chat_activity","level":0.42,"msgs_per_min":8.4,"target":20,"triggered":false,"cooldown":false,"live":true,"ts":"2026-12-24T12:00:00Z"}`},
		"offline": {offline, `{"type":"chat_activity","level":0,"msgs_per_min":0,"target":20,"triggered":false,"cooldown":false,"live":false,"ts":"2026-12-24T12:00:00Z"}`},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(ActivityFrame(tc.req, commandAt))
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("frame = %s\nwant    %s", raw, tc.want)
			}
		})
	}
}

func TestValidateActivityRequest(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*ActivityRequest){
		"typical":   func(*ActivityRequest) {},
		"quiet":     func(r *ActivityRequest) { r.Level, r.MsgsPerMin = 0, 0 },
		"triggered": func(r *ActivityRequest) { r.Level, r.MsgsPerMin, r.Triggered, r.Cooldown = 1, 400, true, true },
		"offline":   func(r *ActivityRequest) { r.Level, r.MsgsPerMin, r.Live = 0, 0, false },
	} {
		r := validActivity()
		change(&r)
		if err := ValidateActivityRequest(r); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, breakIt := range map[string]func(*ActivityRequest){
		"no channel":        func(r *ActivityRequest) { r.ChannelTwitchID = " " },
		"long channel":      func(r *ActivityRequest) { r.ChannelTwitchID = strings.Repeat("1", maxCommandIDLen+1) },
		"negative level":    func(r *ActivityRequest) { r.Level = -0.1 },
		"level over 1":      func(r *ActivityRequest) { r.Level = 1.01 },
		"NaN level":         func(r *ActivityRequest) { r.Level = math.NaN() },
		"negative rate":     func(r *ActivityRequest) { r.MsgsPerMin = -1 },
		"huge rate":         func(r *ActivityRequest) { r.MsgsPerMin = MaxActivityMsgsPerMin + 1 },
		"no target":         func(r *ActivityRequest) { r.Target = 0 },
		"huge target":       func(r *ActivityRequest) { r.Target = MaxActivityMsgsPerMin + 1 },
		"offline level":     func(r *ActivityRequest) { r.Live, r.MsgsPerMin = false, 0 },
		"offline rate":      func(r *ActivityRequest) { r.Live, r.Level = false, 0 },
		"offline triggered": func(r *ActivityRequest) { r.Live, r.Level, r.MsgsPerMin, r.Triggered = false, 0, 0, true },
	} {
		r := validActivity()
		breakIt(&r)
		if err := ValidateActivityRequest(r); !errors.Is(err, ErrInvalidActivity) {
			t.Errorf("%s: err = %v, want ErrInvalidActivity", name, err)
		}
	}
}
