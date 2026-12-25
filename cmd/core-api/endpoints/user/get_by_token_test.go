package user

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	userlib "github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// With the greeting off, the profile body must be exactly the user, as before
// the flag existed.
func TestProfileGreetingFlag(t *testing.T) {
	login := "alice"
	u := &userlib.User{Id: 7, TwitchLogin: &login, BotOptIn: true}
	plain, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	for enabled, want := range map[bool]string{
		false: string(plain),
		true:  strings.TrimSuffix(string(plain), "}") + `,"greeting_enabled":true}`,
	} {
		rec := httptest.NewRecorder()
		c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/profile", nil), rec)
		c.Set("user", u)
		if err := getProfileHandler(enabled)(c); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("enabled=%v:\n got %s\nwant %s", enabled, got, want)
		}
	}
}
