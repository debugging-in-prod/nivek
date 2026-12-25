package coreconfig

import (
	"testing"

	"github.com/kelseyhightower/envconfig"
)

func validTestConfig() CoreAPIConfig {
	return CoreAPIConfig{
		TwitchClientID:      "client",
		TwitchClientSecret:  "secret",
		TwitchRedirectURI:   "https://example.com/api/auth/twitch/callback",
		FrontendBaseURL:     "https://example.com",
		SessionCookieSecure: true,
		SessionTTLMinutes:   480,
	}
}

func TestValidateAcceptsHTTPSProductionConfig(t *testing.T) {
	cfg := validTestConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateAllowsInsecureLoopbackOnly(t *testing.T) {
	cfg := validTestConfig()
	cfg.TwitchRedirectURI = "http://localhost:8080/api/auth/twitch/callback"
	cfg.FrontendBaseURL = "http://localhost:3000"
	cfg.SessionCookieSecure = false
	if err := cfg.Validate(); err != nil {
		t.Fatalf("loopback config rejected: %v", err)
	}

	cfg.TwitchRedirectURI = "http://example.com/api/auth/twitch/callback"
	cfg.FrontendBaseURL = "http://example.com"
	if err := cfg.Validate(); err == nil {
		t.Fatal("insecure non-loopback config was accepted")
	}
}

func TestValidateRejectsWrongCallbackPath(t *testing.T) {
	cfg := validTestConfig()
	cfg.TwitchRedirectURI = "https://example.com/auth/twitch/callback"
	if err := cfg.Validate(); err == nil {
		t.Fatal("wrong callback path was accepted")
	}
}

func TestValidateOverlayDisabledWhenBothEmpty(t *testing.T) {
	cfg := validTestConfig() // overlay fields empty -> relay disabled
	if err := cfg.Validate(); err != nil {
		t.Fatalf("empty overlay config rejected: %v", err)
	}
}

func TestValidateOverlayAcceptsBothSet(t *testing.T) {
	cfg := validTestConfig()
	cfg.OverlayEventSubSecret = "overlay-secret"
	cfg.OverlayEventSubCallbackURL = "https://peanutbudderbot.com/api/overlay/eventsub"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid overlay config rejected: %v", err)
	}
}

func TestValidateOverlayRejectsPartial(t *testing.T) {
	// Secret without callback: an empty callback would silently point overlay
	// subs at the bot's webhook.
	cfg := validTestConfig()
	cfg.OverlayEventSubSecret = "overlay-secret"
	if err := cfg.Validate(); err == nil {
		t.Fatal("overlay secret without callback was accepted")
	}

	// Callback without secret.
	cfg = validTestConfig()
	cfg.OverlayEventSubCallbackURL = "https://peanutbudderbot.com/api/overlay/eventsub"
	if err := cfg.Validate(); err == nil {
		t.Fatal("overlay callback without secret was accepted")
	}
}

func TestValidateOverlayRejectsBadCallback(t *testing.T) {
	// Wrong path.
	cfg := validTestConfig()
	cfg.OverlayEventSubSecret = "overlay-secret"
	cfg.OverlayEventSubCallbackURL = "https://peanutbudderbot.com/eventsub"
	if err := cfg.Validate(); err == nil {
		t.Fatal("overlay callback with wrong path was accepted")
	}

	// Insecure non-loopback.
	cfg = validTestConfig()
	cfg.OverlayEventSubSecret = "overlay-secret"
	cfg.OverlayEventSubCallbackURL = "http://peanutbudderbot.com/api/overlay/eventsub"
	if err := cfg.Validate(); err == nil {
		t.Fatal("overlay callback over http (non-loopback) was accepted")
	}
}

func TestValidateExtensionDisabledWhenBothEmpty(t *testing.T) {
	cfg := validTestConfig() // extension fields empty -> disabled
	if err := cfg.Validate(); err != nil {
		t.Fatalf("empty extension config rejected: %v", err)
	}
	if cfg.ExtensionEnabled() {
		t.Fatal("ExtensionEnabled true with no config")
	}
}

func TestValidateExtensionAcceptsFullConfig(t *testing.T) {
	cfg := validTestConfig()
	cfg.OverlayExtensionClientID = "abcdef123456"
	cfg.OverlayExtensionSecret = "c2VjcmV0LWtleS0zMg==" // base64
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid extension config rejected: %v", err)
	}
	if !cfg.ExtensionEnabled() {
		t.Fatal("ExtensionEnabled false with full config")
	}
	if got := cfg.ExtensionAllowedOrigin(); got != "https://abcdef123456.ext-twitch.tv" {
		t.Fatalf("derived origin = %q", got)
	}
}

func TestValidateExtensionRejectsPartial(t *testing.T) {
	cfg := validTestConfig()
	cfg.OverlayExtensionClientID = "abcdef123456"
	if err := cfg.Validate(); err == nil {
		t.Fatal("extension client id without secret was accepted")
	}

	cfg = validTestConfig()
	cfg.OverlayExtensionSecret = "c2VjcmV0"
	if err := cfg.Validate(); err == nil {
		t.Fatal("extension secret without client id was accepted")
	}
}

func TestValidateExtensionRejectsNonBase64Secret(t *testing.T) {
	cfg := validTestConfig()
	cfg.OverlayExtensionClientID = "abcdef123456"
	cfg.OverlayExtensionSecret = "not valid base64 !!!"
	if err := cfg.Validate(); err == nil {
		t.Fatal("non-base64 extension secret was accepted")
	}
}

func TestExtensionAllowedOriginOverride(t *testing.T) {
	cfg := validTestConfig()
	cfg.OverlayExtensionClientID = "abcdef123456"
	cfg.OverlayExtensionSecret = "c2VjcmV0"
	cfg.OverlayExtensionOrigin = "https://localhost:8080/"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("override origin rejected: %v", err)
	}
	if got := cfg.ExtensionAllowedOrigin(); got != "https://localhost:8080" {
		t.Fatalf("override origin = %q", got)
	}
}

func TestValidateExtensionAcceptsUnpaddedSecret(t *testing.T) {
	// Twitch's console gives the extension secret WITHOUT "=" padding. It must
	// pass validation (this is the config-side twin of the boot crash fix).
	cfg := validTestConfig()
	cfg.OverlayExtensionClientID = "abcdef123456"
	cfg.OverlayExtensionSecret = "c2VjcmV0LWtleS0zMg" // "c2VjcmV0LWtleS0zMg==" without padding
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unpadded extension secret rejected: %v", err)
	}
}

// The retired allowlist variable is still set in production's environment.
// Whatever it holds, parsing and validation must succeed and the download must
// stay enabled.
func TestRetiredDownloadAllowlistIsIgnored(t *testing.T) {
	t.Chdir(t.TempDir()) // no stray .env
	t.Setenv("TWITCH_CLIENT_ID", "client")
	t.Setenv("TWITCH_CLIENT_SECRET", "secret")
	t.Setenv("TWITCH_REDIRECT_URI", "https://example.com/api/auth/twitch/callback")
	t.Setenv("FRONTEND_BASE_URL", "https://example.com")
	t.Setenv("OVERLAY_EVENTSUB_SECRET", "")
	t.Setenv("OVERLAY_EVENTSUB_CALLBACK_URL", "")
	t.Setenv("OVERLAY_DOWNLOAD_PATH", "/dist/build.zip")
	for _, allowlist := range []string{"", "someone,other", " ,, not a login !!"} {
		t.Setenv("OVERLAY_DOWNLOAD_ALLOWLIST", allowlist)
		cfg := Parse()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("allowlist %q: config rejected: %v", allowlist, err)
		}
		if !cfg.OverlayDownloadEnabled() {
			t.Fatalf("allowlist %q: download disabled", allowlist)
		}
	}
}

func TestOverlayDownloadDisabledWithoutPath(t *testing.T) {
	for _, path := range []string{"", "  "} {
		if (CoreAPIConfig{OverlayDownloadPath: path}).OverlayDownloadEnabled() {
			t.Fatalf("path %q: download enabled", path)
		}
	}
}

func TestGreetingLLMAPIKeyFromEnv(t *testing.T) {
	for _, key := range []string{"", "test-key"} {
		t.Setenv("GREETING_LLM_API_KEY", key)
		var cfg CoreAPIConfig
		if err := envconfig.Process("", &cfg); err != nil {
			t.Fatal(err)
		}
		if got := cfg.GreetingLLM().APIKey; got != key {
			t.Errorf("APIKey = %q, want %q", got, key)
		}
	}
}
