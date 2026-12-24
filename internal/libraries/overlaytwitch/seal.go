package overlaytwitch

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// sealPrefix versions the sealed format, so it can change without guessing.
const sealPrefix = "v1:"

var errUnseal = errors.New("cannot open sealed Twitch token")

// sealer encrypts tokens at rest (AES-256-GCM), so a database disclosure alone
// does not hand out Twitch credentials.
//
// The key is derived from the Twitch client secret: core-api already requires
// it, and a refresh token is useless without it anyway. Rotating the client
// secret makes stored tokens unreadable, which surfaces as
// CodeReauthRequired until the broadcaster signs in again.
type sealer struct{ aead cipher.AEAD }

func newSealer(clientSecret string) (*sealer, error) {
	if clientSecret == "" {
		return nil, errors.New("twitch client secret is required to seal tokens")
	}
	mac := hmac.New(sha256.New, []byte(clientSecret))
	mac.Write([]byte("nivek twitch_user_token v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, fmt.Errorf("token cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("token cipher: %w", err)
	}
	return &sealer{aead: aead}, nil
}

// sealContext binds a sealed value to its row and column, so one copied to
// another user's row does not open.
func sealContext(userID int, column string) []byte {
	return fmt.Appendf(nil, "%d/%s", userID, column)
}

func (s *sealer) seal(plain string, userID int, column string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("seal token: %w", err)
	}
	out := s.aead.Seal(nonce, nonce, []byte(plain), sealContext(userID, column))
	return sealPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

func (s *sealer) open(sealed string, userID int, column string) (string, error) {
	enc, ok := strings.CutPrefix(sealed, sealPrefix)
	if !ok {
		return "", errUnseal
	}
	raw, err := base64.RawStdEncoding.DecodeString(enc)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", errUnseal
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], sealContext(userID, column))
	if err != nil {
		return "", errUnseal
	}
	return string(plain), nil
}
