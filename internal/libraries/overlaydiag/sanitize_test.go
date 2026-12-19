package overlaydiag

import (
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	// Fixture values are made up; none is a real credential.
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain text untouched", "relay connected, seq=411 kind=cheer", "relay connected, seq=411 kind=cheer"},
		{"device token", "hello token rsov_AbC-123_xyzAbC-123_xyz", "hello token rsov_[REDACTED]"},
		{"device token in json", `{"type":"hello","since":4,"t":"rsov_abcDEF123"}`, `{"type":"hello","since":4,"t":"rsov_[REDACTED]"}`},
		{"irc oauth", "PASS oauth:abcdef0123456789abcdef012345", "PASS oauth:[REDACTED]"},
		{"oauth upper case", "PASS OAUTH:abc123", "PASS oauth:[REDACTED]"},
		{"bearer", "sent Bearer abc.def-ghi_jkl~mno+pq/rs== to helix", "sent Bearer [REDACTED] to helix"},
		{"authorization header", "Authorization: Bearer abc123def", "Authorization: [REDACTED]"},
		{"authorization basic", "authorization=Basic dXNlcjpwYXNz", "authorization=[REDACTED]"},
		{"access_token query", "GET /cb?access_token=abc123&scope=bits", "GET /cb?access_token=[REDACTED]&scope=bits"},
		{"refresh_token json", `{"refresh_token": "r3fr3sh", "expires_in": 100}`, `{"refresh_token": "[REDACTED]", "expires_in": 100}`},
		{"client_secret", "twitch_client_secret = s3cr3tvalue", "twitch_client_secret = [REDACTED]"},
		{"obs password", `obs_password="hunter2" host=localhost`, `obs_password="[REDACTED]" host=localhost`},
		{"password colon", "password: hunter2", "password: [REDACTED]"},
		{"device_token key", "device_token=whatever", "device_token=[REDACTED]"},
		{"api key", "api_key=k1 apikey=k2 API-KEY: k3", "api_key=[REDACTED] apikey=[REDACTED] API-KEY: [REDACTED]"},
		{"jwt", "id eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl end", "id [REDACTED] end"},
		{"tokens word not a key", "tokens: 5 token_count=3", "tokens: 5 token_count=3"},
		{"nul removed", "a\x00b", "ab"},
		{"invalid utf8 replaced", "a\xffb", "a\uFFFDb"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Sanitize(tc.in)
			if got != tc.want {
				t.Fatalf("Sanitize(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
			if again := Sanitize(got); again != got {
				t.Fatalf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestSanitizeLeavesNoSecrets(t *testing.T) {
	secrets := []string{"rsov_SECRETdevice", "oauth:SECRETirc", "SECRETbearer", "SECRETpw", "SECRETcs"}
	in := strings.Join([]string{
		"[relay] hello rsov_SECRETdevice",
		"[irc] PASS oauth:SECRETirc",
		"[helix] Authorization: Bearer SECRETbearer",
		"[obs] connect password=SECRETpw",
		`[cfg] {"client_secret":"SECRETcs"}`,
	}, "\n")
	out := Sanitize(in)
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("sanitized output still contains %q:\n%s", s, out)
		}
	}
	if got := strings.Count(out, "\n"); got != 4 {
		t.Errorf("line structure changed: %d newlines, want 4", got)
	}
}
