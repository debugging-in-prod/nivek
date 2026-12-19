package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaydiag"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// testDeviceToken is a well-formed but made-up device token.
var testDeviceToken = overlayrelay.TokenPrefix + strings.Repeat("A", 43)

// fakeDiagAuth accepts only testDeviceToken, as device 7.
type fakeDiagAuth struct {
	err   error
	calls int
}

func (f *fakeDiagAuth) AuthenticateDevice(token string) (*overlayrelay.Device, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if !overlayrelay.LooksLikeToken(token) || token != testDeviceToken {
		return nil, overlayrelay.ErrDeviceNotFound
	}
	return &overlayrelay.Device{Id: 7, UserId: 3}, nil
}

// fakeDiagSubmitter runs the real validation/redaction (overlaydiag.Normalize)
// and records what would be stored.
type fakeDiagSubmitter struct {
	err      error
	stored   []overlaydiag.Diagnostic
	deviceID int
}

func (f *fakeDiagSubmitter) Submit(_ context.Context, deviceID int, up overlaydiag.Upload) (overlaydiag.Receipt, error) {
	if f.err != nil {
		return overlaydiag.Receipt{}, f.err
	}
	row, err := overlaydiag.Normalize(up)
	if err != nil {
		return overlaydiag.Receipt{}, err
	}
	f.deviceID = deviceID
	row.DeviceId = deviceID
	f.stored = append(f.stored, row)
	return overlaydiag.Receipt{Id: int64(len(f.stored)), ReceivedAt: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}, nil
}

type diagReq struct {
	auth        string
	contentType string
	body        string
	header      map[string]string
}

func runDiag(t *testing.T, auth *fakeDiagAuth, sub *fakeDiagSubmitter, r diagReq) *httptest.ResponseRecorder {
	t.Helper()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	req := httptest.NewRequest(http.MethodPost, "/api/overlay/diagnostics", strings.NewReader(r.body))
	if r.auth != "" {
		req.Header.Set(echo.HeaderAuthorization, r.auth)
	}
	if r.contentType != "" {
		req.Header.Set(echo.HeaderContentType, r.contentType)
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	if err := diagnosticsHandler(auth, sub, logger)(c); err != nil {
		t.Fatalf("handler error: %v", err)
	}
	return rec
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body["error"]
}

// validDiagJSON is exactly what the overlay's RSDiagnostics.build_payload
// sends (JSON.stringify of it): a token in a file name and in the content,
// Godot's invalid "\v" escape and a raw control byte (\x01) in a string.
const validDiagJSON = `{"schema":1,"app_version":"2024.11.10.1","platform":"Windows","engine":"4.6.1-stable (official)","sent_at":"2026-12-19T12:00:00Z","trigger":"manual","logs":[{"name":"godot.log","content":"boot\nhello rsov_leakedTOKEN123\nPASS oauth:abc123\n"},{"name":"rsov_inName.log","content":"obs_password=hunter2 then\vtab` + "\x01" + `end"}]}`

// legacyDiagJSON is the earlier contract (string logs, old field names).
const legacyDiagJSON = `{"overlay_version":"0.9.1","os":"Windows 11","godot_version":"4.5.stable","sent_at":"2026-12-19T11:59:00Z","logs":"boot\nhello rsov_leakedTOKEN123\nPASS oauth:abc123\nobs_password=hunter2"}`

func TestDiagnosticsAuthRejected(t *testing.T) {
	tests := []struct {
		name string
		auth string
	}{
		{"missing", ""},
		{"wrong scheme", "Basic " + testDeviceToken},
		{"empty bearer", "Bearer "},
		{"malformed token", "Bearer not-a-device-token"},
		{"wrong prefix", "Bearer rsxx_" + strings.Repeat("A", 43)},
		{"unknown or revoked token", "Bearer " + overlayrelay.TokenPrefix + strings.Repeat("B", 43)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sub := &fakeDiagSubmitter{}
			rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: tc.auth, contentType: "application/json", body: validDiagJSON})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if rec.Header().Get(echo.HeaderWWWAuthenticate) != "Bearer" {
				t.Errorf("missing WWW-Authenticate")
			}
			if errorBody(t, rec) != "unauthorized" {
				t.Errorf("body = %s", rec.Body.String())
			}
			if len(sub.stored) != 0 {
				t.Errorf("stored an unauthenticated upload")
			}
		})
	}
}

func TestDiagnosticsAuthBackendError(t *testing.T) {
	sub := &fakeDiagSubmitter{}
	rec := runDiag(t, &fakeDiagAuth{err: errors.New("db down")}, sub, diagReq{auth: "Bearer " + testDeviceToken, contentType: "application/json", body: validDiagJSON})
	if rec.Code != http.StatusInternalServerError || errorBody(t, rec) != "internal server error" {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestDiagnosticsAcceptedOverlayPayload(t *testing.T) {
	sub := &fakeDiagSubmitter{}
	rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{
		auth:        "Bearer " + testDeviceToken,
		contentType: "application/json",
		body:        validDiagJSON,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if len(sub.stored) != 1 || sub.deviceID != 7 {
		t.Fatalf("stored %d rows for device %d", len(sub.stored), sub.deviceID)
	}
	got := sub.stored[0]
	want := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	if got.OverlayVersion != "2024.11.10.1" || got.OS != "Windows" || got.GodotVersion != "4.6.1-stable (official)" ||
		got.UploadTrigger != "manual" || got.ClientSentAt == nil || !got.ClientSentAt.Equal(want) {
		t.Errorf("metadata = %+v", got)
	}
	wantLogs := "=== godot.log ===\nboot\nhello rsov_[REDACTED]\nPASS oauth:[REDACTED]\n" +
		"\n=== rsov_[REDACTED].log ===\nobs_password=[REDACTED] then\vtab\x01end\n"
	if got.Logs != wantLogs {
		t.Errorf("Logs = %q, want %q", got.Logs, wantLogs)
	}
}

// The overlay's largest report (160 Ki characters, here all 4-byte UTF-8)
// fits the body limit.
func TestDiagnosticsOverlayMaxPayloadFits(t *testing.T) {
	type file struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	emoji := "\U0001F600"
	files := []file{
		{"a.log", strings.Repeat(emoji, 64<<10)},
		{"b.log", strings.Repeat(emoji, 64<<10)},
		{"c.log", strings.Repeat(emoji, 32<<10)},
	}
	logs, _ := json.Marshal(files)
	body := `{"schema":1,"app_version":"1","platform":"Linux","engine":"4.6.1","sent_at":"2026-12-19T12:00:00Z","trigger":"startup","logs":` + string(logs) + `}`
	if len(body) > overlaydiag.MaxRequestBytes || len(body) < 640<<10 {
		t.Fatalf("test body is %d bytes", len(body))
	}
	sub := &fakeDiagSubmitter{}
	rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: "Bearer " + testDeviceToken, contentType: "application/json", body: body})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if sub.stored[0].UploadTrigger != "startup" {
		t.Errorf("trigger = %q", sub.stored[0].UploadTrigger)
	}
}

func TestGodotJSONCompat(t *testing.T) {
	tests := []struct{ in, want string }{
		{`{"a":"x\vy"}`, `{"a":"x\u000by"}`},
		{"{\"a\":\"x\x01\x1fy\"}", `{"a":"x\u0001\u001fy"}`},
		{`{"a":"x\\vy"}`, `{"a":"x\\vy"}`},                       // escaped backslash, then a plain v
		{`{"a":"q\"\v"}`, `{"a":"q\"\u000b"}`},                   // escaped quote keeps the string open
		{"{\"a\":1,\n\t\"b\":\"\"}", "{\"a\":1,\n\t\"b\":\"\"}"}, // whitespace outside strings untouched
	}
	for _, tc := range tests {
		if got := string(godotJSONCompat([]byte(tc.in))); got != tc.want {
			t.Errorf("godotJSONCompat(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	valid := []byte(validDiagJSON[:20])
	if got := godotJSONCompat(valid); &got[0] != &valid[0] {
		t.Errorf("valid JSON was copied")
	}
}

func TestDiagnosticsAcceptedLegacyJSON(t *testing.T) {
	sub := &fakeDiagSubmitter{}
	rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{
		auth:        "bearer " + testDeviceToken, // scheme is case-insensitive
		contentType: "application/json; charset=utf-8",
		body:        legacyDiagJSON,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var receipt struct {
		ID         int64     `json:"id"`
		ReceivedAt time.Time `json:"received_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || receipt.ID != 1 || receipt.ReceivedAt.IsZero() {
		t.Fatalf("receipt %s (%v)", rec.Body.String(), err)
	}
	if len(sub.stored) != 1 || sub.deviceID != 7 {
		t.Fatalf("stored %d rows for device %d", len(sub.stored), sub.deviceID)
	}
	got := sub.stored[0]
	if got.OverlayVersion != "0.9.1" || got.OS != "Windows 11" || got.GodotVersion != "4.5.stable" || got.ClientSentAt == nil {
		t.Errorf("metadata = %+v", got)
	}
	want := "boot\nhello rsov_[REDACTED]\nPASS oauth:[REDACTED]\nobs_password=[REDACTED]"
	if got.Logs != want {
		t.Errorf("Logs = %q, want %q", got.Logs, want)
	}
	if strings.Contains(rec.Body.String(), "rsov_") {
		t.Errorf("response echoes token-like text: %s", rec.Body.String())
	}
}

func TestDiagnosticsAcceptedTextPlain(t *testing.T) {
	sub := &fakeDiagSubmitter{}
	rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{
		auth:        "Bearer " + testDeviceToken,
		contentType: "text/plain; charset=utf-8",
		body:        "line one\nAuthorization: Bearer abc.def\n",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if got := sub.stored[0].Logs; got != "line one\nAuthorization: [REDACTED]\n" {
		t.Errorf("Logs = %q", got)
	}
}

func TestDiagnosticsOversize(t *testing.T) {
	big := `{"logs":"` + strings.Repeat("a", overlaydiag.MaxRequestBytes) + `"}`
	t.Run("json body over the limit", func(t *testing.T) {
		sub := &fakeDiagSubmitter{}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: "Bearer " + testDeviceToken, contentType: "application/json", body: big})
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
		if len(sub.stored) != 0 {
			t.Errorf("stored an oversize upload")
		}
	})
	t.Run("text body one byte over", func(t *testing.T) {
		sub := &fakeDiagSubmitter{}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: "Bearer " + testDeviceToken, contentType: "text/plain", body: strings.Repeat("a", overlaydiag.MaxRequestBytes+1)})
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
	})
	t.Run("text body exactly at the limit", func(t *testing.T) {
		sub := &fakeDiagSubmitter{}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: "Bearer " + testDeviceToken, contentType: "text/plain", body: strings.Repeat("a", overlaydiag.MaxRequestBytes)})
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
	})
	t.Run("oversize is not checked before auth", func(t *testing.T) {
		rec := runDiag(t, &fakeDiagAuth{}, &fakeDiagSubmitter{}, diagReq{contentType: "application/json", body: big})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
}

func TestDiagnosticsBadRequests(t *testing.T) {
	auth := "Bearer " + testDeviceToken
	tests := []struct {
		name   string
		req    diagReq
		status int
		msg    string
	}{
		{"unknown field", diagReq{contentType: "application/json", body: `{"logs":"x","settings":"tres"}`}, 400, "invalid JSON body"},
		{"unknown field with array logs", diagReq{contentType: "application/json", body: `{"logs":[{"name":"a","content":"x"}],"extra":1}`}, 400, "invalid JSON body"},
		{"unknown key in logs entry", diagReq{contentType: "application/json", body: `{"logs":[{"name":"a","content":"x","path":"/home/me"}]}`}, 400, "logs entries must be"},
		{"logs entry not an object", diagReq{contentType: "application/json", body: `{"logs":["x"]}`}, 400, "logs entries must be"},
		{"logs entry null", diagReq{contentType: "application/json", body: `{"logs":[null]}`}, 400, "logs entries must be"},
		{"logs entry content wrong type", diagReq{contentType: "application/json", body: `{"logs":[{"name":"a","content":5}]}`}, 400, "logs entries must be"},
		{"empty logs array", diagReq{contentType: "application/json", body: `{"logs":[]}`}, 400, "logs required"},
		{"all-blank logs contents", diagReq{contentType: "application/json", body: `{"logs":[{"name":"a.log","content":" \n"},{"name":"b.log","content":""}]}`}, 400, "logs required"},
		{"too many logs entries", diagReq{contentType: "application/json", body: `{"logs":[` + strings.Repeat(`{"name":"a","content":"x"},`, overlaydiag.MaxLogFiles) + `{"name":"a","content":"x"}]}`}, 400, "at most 10 entries"},
		{"logs entry name too long", diagReq{contentType: "application/json", body: `{"logs":[{"name":"` + strings.Repeat("n", overlaydiag.MaxLogNameLen+1) + `","content":"x"}]}`}, 400, "logs[0].name must be at most"},
		{"logs object", diagReq{contentType: "application/json", body: `{"logs":{"name":"a"}}`}, 400, "logs must be an array"},
		{"missing logs", diagReq{contentType: "application/json", body: `{"schema":1,"trigger":"manual"}`}, 400, "logs required"},
		{"unsupported schema", diagReq{contentType: "application/json", body: `{"schema":2,"logs":"x"}`}, 400, "schema 2 is not supported"},
		{"schema not an integer", diagReq{contentType: "application/json", body: `{"schema":1.5,"logs":"x"}`}, 400, "invalid JSON body"},
		{"new and legacy name both", diagReq{contentType: "application/json", body: `{"platform":"Linux","os":"Linux","logs":"x"}`}, 400, "send platform or os, not both"},
		{"trigger too long", diagReq{contentType: "application/json", body: `{"trigger":"` + strings.Repeat("t", overlaydiag.MaxTriggerLen+1) + `","logs":"x"}`}, 400, "trigger must be at most"},
		{"not json", diagReq{contentType: "application/json", body: `logs=x`}, 400, "invalid JSON body"},
		{"trailing data", diagReq{contentType: "application/json", body: `{"logs":"x"}{"logs":"y"}`}, 400, "invalid JSON body"},
		{"logs wrong type", diagReq{contentType: "application/json", body: `{"logs":42}`}, 400, "logs must be an array"},
		{"empty logs", diagReq{contentType: "application/json", body: `{"logs":""}`}, 400, "logs required"},
		{"field too long", diagReq{contentType: "application/json", body: `{"os":"` + strings.Repeat("o", overlaydiag.MaxOSLen+1) + `","logs":"x"}`}, 400, "os must be at most"},
		{"bad sent_at", diagReq{contentType: "application/json", body: `{"sent_at":"soon","logs":"x"}`}, 400, "sent_at must be an RFC 3339"},
		{"no content type", diagReq{body: `{"logs":"x"}`}, 415, "content-type"},
		{"multipart", diagReq{contentType: "multipart/form-data; boundary=x", body: "--x--"}, 415, "content-type"},
		{"gzip", diagReq{contentType: "application/json", body: `{"logs":"x"}`, header: map[string]string{echo.HeaderContentEncoding: "gzip"}}, 415, "content-encoding"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.auth = auth
			sub := &fakeDiagSubmitter{}
			rec := runDiag(t, &fakeDiagAuth{}, sub, tc.req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
			if msg := errorBody(t, rec); !strings.Contains(msg, tc.msg) {
				t.Errorf("error = %q, want it to contain %q", msg, tc.msg)
			}
			if len(sub.stored) != 0 {
				t.Errorf("stored a rejected upload")
			}
		})
	}
}

func TestDiagnosticsSubmitErrors(t *testing.T) {
	auth := "Bearer " + testDeviceToken
	t.Run("rate limited", func(t *testing.T) {
		sub := &fakeDiagSubmitter{err: &overlaydiag.RateLimitError{RetryAfter: 90*time.Second + 300*time.Millisecond}}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: auth, contentType: "application/json", body: validDiagJSON})
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if got := rec.Header().Get(echo.HeaderRetryAfter); got != "91" {
			t.Errorf("Retry-After = %q, want 91", got)
		}
	})
	t.Run("device revoked mid-request", func(t *testing.T) {
		sub := &fakeDiagSubmitter{err: overlaydiag.ErrDeviceInactive}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: auth, contentType: "application/json", body: validDiagJSON})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
	t.Run("storage failure is generic 500", func(t *testing.T) {
		sub := &fakeDiagSubmitter{err: errors.New("pq: relation does not exist")}
		rec := runDiag(t, &fakeDiagAuth{}, sub, diagReq{auth: auth, contentType: "application/json", body: validDiagJSON})
		if rec.Code != http.StatusInternalServerError || errorBody(t, rec) != "internal server error" {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
	})
}
