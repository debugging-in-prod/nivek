package activity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	activitySvc "github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// fakeActivities records saves per channel.
type fakeActivities struct {
	saved map[string]activitySvc.States
	err   error
}

func (f *fakeActivities) List(_ context.Context, ch string) (activitySvc.States, error) {
	states := activitySvc.States{activitySvc.AutoShout: true, activitySvc.Dad: true}
	for k, v := range f.saved[ch] {
		states[k] = v
	}
	return states, f.err
}

func (f *fakeActivities) Set(_ context.Context, ch string, key activitySvc.Key, enabled bool) error {
	if f.err != nil {
		return f.err
	}
	if f.saved[ch] == nil {
		f.saved[ch] = activitySvc.States{}
	}
	f.saved[ch][key] = enabled
	return nil
}

func quietLogger() logrus.FieldLogger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

func session(twitchID string) *userlib.User { return &userlib.User{TwitchID: &twitchID} }

func call(t *testing.T, h echo.HandlerFunc, user *userlib.User, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/?channel_twitch_id=999", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("key")
	c.SetParamValues(key)
	if user != nil {
		c.Set("user", user)
	}
	if err := h(c); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestUpdateThenGetUsesTheSessionChannel(t *testing.T) {
	fake := &fakeActivities{saved: map[string]activitySvc.States{}}
	rec := call(t, updateActivityHandler(fake, quietLogger()), session("1"), "dad", `{"enabled":false,"channel_twitch_id":"999"}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"key":"dad","enabled":false}` {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	if len(fake.saved) != 1 || len(fake.saved["1"]) != 1 {
		t.Fatalf("saved = %v, want only channel 1's dad switch", fake.saved)
	}

	get := getActivitiesHandler(fake, quietLogger())
	for ch, wantDad := range map[string]bool{"1": false, "2": true} {
		var got activitySvc.StatesResponse
		if err := json.Unmarshal(call(t, get, session(ch), "", "").Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Activities[activitySvc.Dad] != wantDad || !got.Activities[activitySvc.AutoShout] {
			t.Errorf("channel %s = %v", ch, got.Activities)
		}
	}
}

func TestStatusCodes(t *testing.T) {
	blank := " "
	cases := []struct {
		name string
		user *userlib.User
		body string
		err  error
		want int
	}{
		{"no session", nil, `{"enabled":true}`, nil, http.StatusUnauthorized},
		{"no linked twitch", &userlib.User{TwitchID: &blank}, `{"enabled":true}`, nil, http.StatusForbidden},
		{"missing enabled", session("1"), `{}`, nil, http.StatusBadRequest},
		{"bad json", session("1"), `{`, nil, http.StatusBadRequest},
		{"unknown", session("1"), `{"enabled":true}`, activitySvc.ErrUnknown, http.StatusNotFound},
		{"unavailable", session("1"), `{"enabled":true}`, activitySvc.ErrUnavailable, http.StatusNotFound},
		{"internal", session("1"), `{"enabled":true}`, errors.New("secret detail"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeActivities{saved: map[string]activitySvc.States{}, err: tc.err}
			rec := call(t, updateActivityHandler(fake, quietLogger()), tc.user, "dad", tc.body)
			if rec.Code != tc.want || strings.Contains(rec.Body.String(), "secret") {
				t.Errorf("got %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if len(fake.saved) != 0 {
				t.Errorf("saved %v on a refused request", fake.saved)
			}
		})
	}
}
