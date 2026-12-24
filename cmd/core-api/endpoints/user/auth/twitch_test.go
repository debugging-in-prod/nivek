package auth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/cmd/core-api/coreconfig"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaytwitch"
)

func quietLogger() *logrus.Logger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	return l
}

// TestNotifySignedIn covers the callback's sign-in hook: it receives the
// broadcaster's Twitch ID, a nil hook is a no-op, and a panicking hook never
// escapes into the callback (the session is already issued by then). The
// callback itself, failed and successful sign-ins included, is covered by
// TestIntegrationTwitchCallback in cmd/core-api/routes.
func TestNotifySignedIn(t *testing.T) {
	t.Run("passes the twitch id", func(t *testing.T) {
		var got []string
		notifySignedIn(quietLogger(), func(id string) { got = append(got, id) }, "12345")
		if len(got) != 1 || got[0] != "12345" {
			t.Fatalf("hook calls = %v, want [12345]", got)
		}
	})

	t.Run("nil hook", func(t *testing.T) {
		notifySignedIn(quietLogger(), nil, "12345")
	})

	t.Run("panicking hook is recovered", func(t *testing.T) {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("panic escaped notifySignedIn: %v", r)
			}
		}()
		notifySignedIn(quietLogger(), func(string) { panic("subscribe failed") }, "12345")
	})
}

type startNivek struct{ nivek.NivekService }

func (startNivek) CustomConfig() any      { return coreconfig.CoreAPIConfig{TwitchClientID: "cid"} }
func (startNivek) Logger() *logrus.Logger { return quietLogger() }

// TestSignInScopes pins the exact scopes requested: the ones EventSub needs
// plus every one the overlay's Twitch calls need.
func TestSignInScopes(t *testing.T) {
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/auth/twitch/start", nil), rec)
	if err := NewTwitchStartEndpoint(startNivek{})(c); err != nil {
		t.Fatal(err)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "channel:bot bits:read channel:read:redemptions channel:read:subscriptions moderator:read:followers " +
		"user:write:chat moderator:manage:announcements moderator:manage:shoutouts channel:manage:raids " +
		"channel:manage:broadcast channel:manage:redemptions"
	got := loc.Query().Get("scope")
	if got != want {
		t.Errorf("scope = %q\nwant    %q", got, want)
	}
	for _, scope := range overlaytwitch.RequiredScopes() {
		if !strings.Contains(" "+got+" ", " "+scope+" ") {
			t.Errorf("sign-in does not request %s, which the overlay needs", scope)
		}
	}
}

type fakeGrants struct {
	userID int
	grant  overlaytwitch.Grant
	ctxErr error
	err    error
}

func (f *fakeGrants) SaveGrant(ctx context.Context, userID int, g overlaytwitch.Grant) error {
	f.userID, f.grant, f.ctxErr = userID, g, ctx.Err()
	return f.err
}

func TestSaveGrant(t *testing.T) {
	logs := &bytes.Buffer{}
	logger := logrus.New()
	logger.SetOutput(logs)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the sign-in's own deadline is spent; storing must still run
	grants := &fakeGrants{err: errors.New("relation does not exist")}
	saveGrant(ctx, logger, grants, 7, "1001", twitchTokenResponse{
		AccessToken: "secret-a", RefreshToken: "secret-r", ExpiresIn: 3600, Scope: []string{"bits:read"},
	})
	want := overlaytwitch.Grant{TwitchUserID: "1001", AccessToken: "secret-a", RefreshToken: "secret-r", Scopes: []string{"bits:read"}, ExpiresIn: time.Hour}
	if grants.userID != 7 || !reflect.DeepEqual(grants.grant, want) || grants.ctxErr != nil {
		t.Fatalf("saved %d %+v (ctx %v)", grants.userID, grants.grant, grants.ctxErr)
	}
	if !strings.Contains(logs.String(), "relation does not exist") || strings.Contains(logs.String(), "secret-") {
		t.Fatalf("log = %s", logs)
	}
}
