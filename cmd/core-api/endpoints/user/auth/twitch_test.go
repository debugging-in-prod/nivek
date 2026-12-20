package auth

import (
	"io"
	"os"
	"regexp"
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
// escapes into the callback (the session is already issued by then).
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

// TestCallbackRunsSignInHook guards the callback's success path: the hook runs
// after the session is issued and before the landing redirect, with the
// Twitch profile's ID, and never on a failed sign-in (every failure returns
// through fail before it).
func TestCallbackRunsSignInHook(t *testing.T) {
	src, err := os.ReadFile("twitch.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?s)NewSession\(c, usr\).*?notifySignedIn\(svc\.Logger\(\), onSignedIn, profile\.ID\)\s*return redirectToLanding\(c, cfg, ""\)`)
	if !re.Match(src) {
		t.Error(`the callback must call notifySignedIn(svc.Logger(), onSignedIn, profile.ID) after NewSession and right before the success redirect`)
	}
}

// TestCallbackSharesChannelPointsSync guards register.go: the OAuth callback
// gets the same channel points subscription sync as the currency settings
// save, so re-authorizing to grant channel:read:redemptions creates the
// redemption subscription under the shared per-broadcaster lock.
func TestCallbackSharesChannelPointsSync(t *testing.T) {
	src, err := os.ReadFile("../../../routes/register.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`channelPointsSync := overlay\.NewChannelPointsSubscriptionSync\(svc, overlayRelay, overlaySubLocks, overlayEnabledSubs\)`),
		regexp.MustCompile(`(?m)^\s*e\.GET\(apilib\.GetTwitchCallback, auth\.NewTwitchCallbackEndpoint\(svc, channelPointsSync\)\)\s*$`),
		regexp.MustCompile(`currencyEp\.NewPutSettingsEndpoint\(svc, channelPointsSync\)`),
	} {
		if !want.Match(src) {
			t.Errorf("register.go must match %s", want)
		}
	}
}
