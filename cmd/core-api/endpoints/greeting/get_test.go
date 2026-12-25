package greeting

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	greetingSvc "github.com/tim-the-toolman-taylor/nivek/internal/libraries/greeting"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

type fakeGreetings struct{ got greetingSvc.Channel }

func (f *fakeGreetings) Get(ch greetingSvc.Channel) greetingSvc.Result {
	f.got = ch
	return greetingSvc.Result{Greeting: "Welcome back!"}
}

func serve(t *testing.T, g greetingGetter, user *userlib.User) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/greeting", nil), rec)
	if user != nil {
		c.Set("user", user)
	}
	if err := getGreetingHandler(g)(c); err != nil {
		t.Fatal(err)
	}
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func TestGetGreeting(t *testing.T) {
	id, login := "1", "alice"
	user := &userlib.User{TwitchID: &id, TwitchLogin: &login}

	fake := &fakeGreetings{}
	if code, body := serve(t, fake, user); code != http.StatusOK || body != `{"greeting":"Welcome back!"}` {
		t.Errorf("got %d %s", code, body)
	}
	if fake.got != (greetingSvc.Channel{TwitchID: "1", Login: "alice", Name: "alice"}) {
		t.Errorf("channel = %+v", fake.got)
	}
	if code, _ := serve(t, fake, nil); code != http.StatusUnauthorized {
		t.Errorf("no session = %d, want 401", code)
	}
}

func TestGetGreetingDisabledByDefault(t *testing.T) {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	id := "1"
	svc := newService(coreconfig.CoreAPIConfig{}, logger)
	if svc != nil {
		t.Fatal("zero config built a service")
	}
	if code, body := serve(t, svc, &userlib.User{TwitchID: &id}); code != http.StatusOK || body != "{}" {
		t.Errorf("got %d %s, want 200 {}", code, body)
	}
}
