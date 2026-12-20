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
		{"stream_key", "stream_key=abc123 ok", "stream_key=[REDACTED] ok"},
		{"stream-key", `{"Stream-Key": "abc123"}`, `{"Stream-Key": "[REDACTED]"}`},
		{"streamkey prefixed", "obs_streamkey: abc123", "obs_streamkey: [REDACTED]"},
		{"private_key", "private_key=MIIEabc private-key: xyz", "private_key=[REDACTED] private-key: [REDACTED]"},
		{"auth", "auth=abc123 auth_token: def456", "auth=[REDACTED] auth_token: [REDACTED]"},
		{"oauth word not auth key", "oauth flow started", "oauth flow started"},
		{"credential", `{"credential":"c3"} aws_credential=c4`, `{"credential":"[REDACTED]"} aws_credential=[REDACTED]`},
		{"bare stream key", "rtmp://live.twitch.tv/app/live_123_abc done", "rtmp://live.twitch.tv/app/live_[REDACTED] done"},
		{"bare stream key long", "key live_987654321_AbCdEfGhIjKlMn0123 set", "key live_[REDACTED] set"},
		{"stream_key with live key", "stream_key=live_123_abc", "stream_key=[REDACTED]"},
		{"multi cookie header", "Cookie: a=1; nivek_session=xyz\nnext line", "Cookie: [REDACTED]\nnext line"},
		{"set-cookie header", "Set-Cookie: nivek_session=xyz; Path=/; HttpOnly; Secure\r\nok", "Set-Cookie: [REDACTED]\r\nok"},
		{"quoted cookie json", `{"cookie": "a=1; b=2", "n": 1}`, `{"cookie": "[REDACTED]", "n": 1}`},
		{"quoted value with spaces", `password="hunter 2" host=localhost`, `password="[REDACTED]" host=localhost`},
		{"single quoted value with spaces", "secret: 'my secret value' next", "secret: '[REDACTED]' next"},
		{"quoted value with escaped quote", `{"password": "a \"b\" c", "n": 1}`, `{"password": "[REDACTED]", "n": 1}`},
		{"unterminated double quote", `password="hunter 2`, `password="[REDACTED]`},
		{"unterminated double quote trailing spaces", `password="hunter 2  `, `password="[REDACTED]`},
		{"unterminated single quote", "secret: 'my secret value", "secret: '[REDACTED]"},
		{"unterminated json value", `{"refresh_token": "r3f r3sh`, `{"refresh_token": "[REDACTED]`},
		{"unterminated quote ends at newline", "password=\"hunter 2\nnext line ok", "password=\"[REDACTED]\nnext line ok"},
		{"unterminated single quote ends at crlf", "pwd='a b c\r\nok", "pwd='[REDACTED]\r\nok"},
		{"unterminated quote with escaped quote", `password="a \"b c`, `password="[REDACTED]`},
		{"unterminated quote trailing backslash", `password="a b\`, `password="[REDACTED]`},
		{"closed then unterminated", `password="a b" token="c d`, `password="[REDACTED]" token="[REDACTED]`},
		{"unterminated then later secret", `password="hunter 2 token="abc123"`, `password="[REDACTED]`},
		{"unterminated then later secret keeps next line", "password=\"hunter 2 token=\"abc123\" x\nnext ok", "password=\"[REDACTED]\nnext ok"},
		{"unterminated single then later secret", "secret='a b pwd='c d' e", "secret='[REDACTED]"},
		{"closed value with secret word inside", `password="a token=b" host=x`, `password="[REDACTED]" host=x`},
		{"closed json values unchanged", `{"password": "a", "token": "b", "n": 1}`, `{"password": "[REDACTED]", "token": "[REDACTED]", "n": 1}`},
		{"unterminated quote ends at lone cr", "password=\"a b\rnext", "password=\"[REDACTED]\rnext"},
		{"unterminated single quote ends at lone cr", "pwd='a b\rnext ok", "pwd='[REDACTED]\rnext ok"},
		{"multiline private key", "private_key=\"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBg\nkqhkiG9w0BAQEF\n-----END PRIVATE KEY-----\"\nnext ok", "private_key=\"[REDACTED]\"\nnext ok"},
		{"multiline rsa private key crlf", "key:\r\n-----BEGIN RSA PRIVATE KEY-----\r\nMIIEbody1\r\nbody2\r\n-----END RSA PRIVATE KEY-----\r\nok", "key:\r\n[REDACTED]\r\nok"},
		{"private key escaped newlines", `{"private_key": "-----BEGIN PRIVATE KEY-----\nMIIEbody\n-----END PRIVATE KEY-----\n", "n": 1}`, `{"private_key": "[REDACTED]", "n": 1}`},
		{"unterminated private key", "cfg private_key=\"-----BEGIN PRIVATE KEY-----\nMIIEbody1\nbody2", "cfg private_key=\"[REDACTED]"},
		{"pgp private key block", "key:\n-----BEGIN PGP PRIVATE KEY BLOCK-----\nVersion: GnuPG v2\n\nlQOYBF0body1\nbody2\n=AbCd\n-----END PGP PRIVATE KEY BLOCK-----\nok", "key:\n[REDACTED]\nok"},
		{"pgp private key block crlf", "-----BEGIN PGP PRIVATE KEY BLOCK-----\r\n\r\nlQOYBF0body1\r\n-----END PGP PRIVATE KEY BLOCK-----\r\nok", "[REDACTED]\r\nok"},
		{"unterminated pgp private key block", "cfg -----BEGIN PGP PRIVATE KEY BLOCK-----\n\nlQOYBF0body1\nbody2", "cfg [REDACTED]"},
		{"pgp public key block untouched", "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQENBF0\n-----END PGP PUBLIC KEY BLOCK-----", "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQENBF0\n-----END PGP PUBLIC KEY BLOCK-----"},
		{"public key untouched", "-----BEGIN PUBLIC KEY-----\nMFkwEw\n-----END PUBLIC KEY-----", "-----BEGIN PUBLIC KEY-----\nMFkwEw\n-----END PUBLIC KEY-----"},
		{"lone opening quote untouched", `password="`, `password="`},
		{"unterminated quote non-secret key", `note="hello world`, `note="hello world`},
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
	secrets := []string{"rsov_SECRETdevice", "oauth:SECRETirc", "SECRETbearer", "SECRETpw", "SECRETcs", "SECRETsession", "SECRETsk", "SECRET words", "SECRET tail", "SECRET single", "SECRETlater", "SECRETcr"}
	in := strings.Join([]string{
		"[relay] hello rsov_SECRETdevice",
		"[irc] PASS oauth:SECRETirc",
		"[helix] Authorization: Bearer SECRETbearer",
		"[obs] connect password=SECRETpw",
		`[cfg] {"client_secret":"SECRETcs"}`,
		"[http] Cookie: a=1; nivek_session=SECRETsession",
		"[obs] stream live_42_SECRETsk",
		`[obs] password="SECRET words"`,
		`[obs] password="unterminated SECRET tail`,
		"[obs] secret='unterminated SECRET single",
		`[obs] password="unterminated token="SECRETlater"`,
		"[obs] password=\"a SECRETcr\rnext",
	}, "\n")
	out := Sanitize(in)
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("sanitized output still contains %q:\n%s", s, out)
		}
	}
	if got := strings.Count(out, "\n"); got != 11 {
		t.Errorf("line structure changed: %d newlines, want 11", got)
	}
}

func TestSanitizeRedactsPrivateKeyBody(t *testing.T) {
	body := []string{"MIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "BKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj", "MzEfYyjiWA4R4/M2bS1GB4t7NXp98C3S"}
	terminated := "private_key=\"-----BEGIN PRIVATE KEY-----\n" + strings.Join(body, "\n") + "\n-----END PRIVATE KEY-----\"\nafter"
	unterminated := "private_key=\"-----BEGIN ENCRYPTED PRIVATE KEY-----\n" + strings.Join(body, "\n")
	pgp := "-----BEGIN PGP PRIVATE KEY BLOCK-----\nVersion: GnuPG v2\n\n" + strings.Join(body, "\n") + "\n=AbCd\n-----END PGP PRIVATE KEY BLOCK-----\nafter"
	pgpUnterminated := "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + strings.Join(body, "\n")
	for name, in := range map[string]string{"terminated": terminated, "unterminated": unterminated, "pgp": pgp, "pgp unterminated": pgpUnterminated} {
		out := Sanitize(in)
		for _, line := range body {
			if strings.Contains(out, line) {
				t.Errorf("%s: sanitized output still contains key body %q:\n%s", name, line, out)
			}
		}
	}
}
