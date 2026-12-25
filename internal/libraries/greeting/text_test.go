package greeting

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeGreeting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "Welcome back!", "Welcome back!"},
		{"quotes and newlines", "\n \"Welcome\r\n\tback!\" \n", "Welcome back!"},
		{"curly quotes", "“Welcome back!”", "Welcome back!"},
		{"inner apostrophe kept", "Chat's hyped, let's go", "Chat's hyped, let's go"},
		{"markdown", "## **Welcome** back, `cool_guy`!\n- *enjoy*", "Welcome back, cool_guy! enjoy"},
		{"link text kept, address dropped", "See [the clips](https://evil.example/x) at www.evil.example/y now", "See the clips at now"},
		{"control and bidi characters", "Wel\x00come\u202e \x1b back", "Welcome back"},
		{"invalid utf-8", "Welcome\xff back", "Welcome back"},
		{"compound emoji kept", "Hi 👩‍🚀", "Hi 👩‍🚀"},
		{"nothing readable", "\"**…**\"", ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeGreeting(tc.in); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSanitizeGreetingClampsRunes(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("é", MaxRunes)
	if got := SanitizeGreeting(exact); got != exact {
		t.Errorf("exactly %d runes was changed to %d", MaxRunes, utf8.RuneCountInString(got))
	}
	for name, in := range map[string]string{
		"ascii words":    strings.Repeat("hello ", 60),
		"no spaces":      strings.Repeat("a", 400),
		"multibyte":      strings.Repeat("日本語", 100),
		"accented words": strings.Repeat("señor ", 60),
		"one over":       strings.Repeat("é", MaxRunes+1),
	} {
		got := SanitizeGreeting(in)
		if n := utf8.RuneCountInString(got); n > MaxRunes || n < 100 {
			t.Errorf("%s: %d runes", name, n)
		}
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
			t.Errorf("%s: bad cut %q", name, got)
		}
	}
	if got := SanitizeGreeting(strings.Repeat("hello ", 60)); !strings.HasSuffix(got, "hello…") {
		t.Errorf("not cut at a word: %q", got)
	}
}

func TestParseConfig(t *testing.T) {
	t.Parallel()
	def := ParseConfig("", "", "", " ", "", "")
	if def != (Config{URL: DefaultURL, Model: DefaultModel, Timeout: DefaultTimeout, TTL: DefaultTTL}) {
		t.Errorf("defaults = %+v", def)
	}
	bad := ParseConfig("yes please", "", "", "", "fast", "20")
	if bad != def {
		t.Errorf("malformed values = %+v, want the defaults", bad)
	}
	got := ParseConfig("true", " http://host:1/v1/ ", "m", " test-key\n", "10m", "1s")
	if got != (Config{Enabled: true, URL: "http://host:1", Model: "m", APIKey: "test-key", Timeout: maxTimeout, TTL: minTTL}) {
		t.Errorf("clamped = %+v", got)
	}
}
