package auth

import (
	"io"
	"testing"

	"github.com/sirupsen/logrus"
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
