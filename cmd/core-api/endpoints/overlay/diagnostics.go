package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlaydiag"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// diagnosticsRequest is the JSON body of POST /api/overlay/diagnostics, as
// the overlay's RSDiagnostics sends it. Unknown fields are refused: the
// endpoint takes sanitized logs and the few metadata values below, nothing
// else. The three legacy names are older aliases of app_version, platform
// and engine (sending both of a pair is refused).
type diagnosticsRequest struct {
	Schema     *int   `json:"schema"`
	AppVersion string `json:"app_version"`
	Platform   string `json:"platform"`
	Engine     string `json:"engine"`
	Trigger    string `json:"trigger"`
	SentAt     string `json:"sent_at"`
	// Logs is an array of diagnosticsLogFile (the overlay's form) or a
	// single string (the older form).
	Logs json.RawMessage `json:"logs"`

	OverlayVersion string `json:"overlay_version"`
	OS             string `json:"os"`
	GodotVersion   string `json:"godot_version"`
}

// diagnosticsLogFile is one entry of the "logs" array.
type diagnosticsLogFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// diagnosticsAuth is the part of overlayrelay.Service the handler uses.
type diagnosticsAuth interface {
	AuthenticateDevice(token string) (*overlayrelay.Device, error)
}

// diagnosticsSubmitter is the part of overlaydiag.NivekOverlayDiagService the
// handler uses.
type diagnosticsSubmitter interface {
	Submit(ctx context.Context, deviceID int, up overlaydiag.Upload) (overlaydiag.Receipt, error)
}

// NewPostDiagnosticsEndpoint receives a sanitized diagnostics log from the
// overlay app's "Send diagnostics" button. Contract:
// docs/OVERLAY_DIAGNOSTICS.md.
//
// Authenticated by the overlay device token as a bearer header (the same
// token and hashed lookup the relay's connect handshake uses), not by a
// dashboard session, so it stays outside the JWT middleware. The caller is a
// desktop app, so no CORS allowance is needed.
func NewPostDiagnosticsEndpoint(svc nivek.NivekService, relay overlayrelay.Service) echo.HandlerFunc {
	return diagnosticsHandler(relay, overlaydiag.NewService(svc), svc.Logger())
}

func diagnosticsError(c echo.Context, status int, msg string) error {
	return c.JSON(status, map[string]string{"error": msg})
}

func diagnosticsHandler(auth diagnosticsAuth, diag diagnosticsSubmitter, logger logrus.FieldLogger) echo.HandlerFunc {
	return func(c echo.Context) error {
		req := c.Request()

		// Authenticate before reading the body, so an unauthenticated caller
		// never gets a payload parsed.
		token := bearerToken(req.Header.Get(echo.HeaderAuthorization))
		if token == "" {
			c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
			return diagnosticsError(c, http.StatusUnauthorized, "unauthorized")
		}
		device, err := auth.AuthenticateDevice(token)
		if err != nil {
			if errors.Is(err, overlayrelay.ErrDeviceNotFound) {
				c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
				return diagnosticsError(c, http.StatusUnauthorized, "unauthorized")
			}
			logger.Errorf("[OverlayDiagnostics] authenticate device: %v", err)
			return diagnosticsError(c, http.StatusInternalServerError, "internal server error")
		}

		if enc := strings.TrimSpace(req.Header.Get(echo.HeaderContentEncoding)); enc != "" && !strings.EqualFold(enc, "identity") {
			return diagnosticsError(c, http.StatusUnsupportedMediaType, "content-encoding not supported")
		}
		if req.ContentLength > overlaydiag.MaxRequestBytes {
			return diagnosticsError(c, http.StatusRequestEntityTooLarge, "body too large")
		}
		body, err := io.ReadAll(io.LimitReader(req.Body, overlaydiag.MaxRequestBytes+1))
		if err != nil {
			// The global BodyLimit middleware errors the read past its own
			// (larger) limit; anything else is a broken client connection.
			return diagnosticsError(c, http.StatusBadRequest, "could not read body")
		}
		if len(body) > overlaydiag.MaxRequestBytes {
			return diagnosticsError(c, http.StatusRequestEntityTooLarge, "body too large")
		}

		var up overlaydiag.Upload
		mediaType, _, _ := mime.ParseMediaType(req.Header.Get(echo.HeaderContentType))
		switch mediaType {
		case echo.MIMEApplicationJSON:
			var msg string
			if up, msg = parseDiagnosticsJSON(body); msg != "" {
				return diagnosticsError(c, http.StatusBadRequest, msg)
			}
		case echo.MIMETextPlain:
			up = overlaydiag.Upload{Logs: string(body)}
		default:
			return diagnosticsError(c, http.StatusUnsupportedMediaType, "content-type must be application/json or text/plain")
		}

		receipt, err := diag.Submit(req.Context(), device.Id, up)
		if err != nil {
			var verr *overlaydiag.ValidationError
			var rerr *overlaydiag.RateLimitError
			switch {
			case errors.As(err, &verr):
				return diagnosticsError(c, http.StatusBadRequest, verr.Msg)
			case errors.As(err, &rerr):
				secs := int(math.Ceil(rerr.RetryAfter.Seconds()))
				c.Response().Header().Set(echo.HeaderRetryAfter, strconv.Itoa(secs))
				return diagnosticsError(c, http.StatusTooManyRequests, "too many diagnostics uploads; try again later")
			case errors.Is(err, overlaydiag.ErrDeviceInactive):
				c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
				return diagnosticsError(c, http.StatusUnauthorized, "unauthorized")
			default:
				logger.Errorf("[OverlayDiagnostics] store upload for device %d: %v", device.Id, err)
				return diagnosticsError(c, http.StatusInternalServerError, "internal server error")
			}
		}

		// Never log the log text or the token.
		logger.Infof("[OverlayDiagnostics] stored upload %d from device %d (%d bytes)", receipt.Id, device.Id, len(body))
		return c.JSON(http.StatusCreated, receipt)
	}
}

// parseDiagnosticsJSON decodes a JSON upload. On failure it returns a
// client-safe 400 message.
func parseDiagnosticsJSON(body []byte) (overlaydiag.Upload, string) {
	const badJSON = "invalid JSON body"
	var in diagnosticsRequest
	if err := decodeStrict(godotJSONCompat(body), &in); err != nil {
		return overlaydiag.Upload{}, badJSON
	}
	up := overlaydiag.Upload{Schema: in.Schema, Trigger: in.Trigger, SentAt: in.SentAt}
	var msg string
	if up.OverlayVersion, msg = oneOf("app_version", in.AppVersion, "overlay_version", in.OverlayVersion); msg != "" {
		return overlaydiag.Upload{}, msg
	}
	if up.OS, msg = oneOf("platform", in.Platform, "os", in.OS); msg != "" {
		return overlaydiag.Upload{}, msg
	}
	if up.GodotVersion, msg = oneOf("engine", in.Engine, "godot_version", in.GodotVersion); msg != "" {
		return overlaydiag.Upload{}, msg
	}

	raw := bytes.TrimSpace(in.Logs)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		// Missing: Normalize answers "logs required".
	case raw[0] == '"':
		if err := json.Unmarshal(raw, &up.Logs); err != nil {
			return overlaydiag.Upload{}, badJSON
		}
	case raw[0] == '[':
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return overlaydiag.Upload{}, badJSON
		}
		if len(entries) > overlaydiag.MaxLogFiles {
			return overlaydiag.Upload{}, fmt.Sprintf("logs must have at most %d entries", overlaydiag.MaxLogFiles)
		}
		up.Files = make([]overlaydiag.LogFile, 0, len(entries))
		for _, e := range entries {
			var f diagnosticsLogFile
			if bytes.Equal(bytes.TrimSpace(e), []byte("null")) || decodeStrict(e, &f) != nil {
				return overlaydiag.Upload{}, `logs entries must be {"name", "content"} objects`
			}
			up.Files = append(up.Files, overlaydiag.LogFile{Name: f.Name, Content: f.Content})
		}
	default:
		return overlaydiag.Upload{}, "logs must be an array of files or a string"
	}
	return up, ""
}

// decodeStrict decodes exactly one JSON value into v, refusing unknown
// fields and trailing data.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

// oneOf returns whichever of a current field and its legacy alias is set,
// or a 400 message when both are.
func oneOf(name, value, legacyName, legacyValue string) (string, string) {
	if value != "" && legacyValue != "" {
		return "", fmt.Sprintf("send %s or %s, not both", name, legacyName)
	}
	if value != "" {
		return value, ""
	}
	return legacyValue, ""
}

// godotJSONCompat rewrites the two things Godot's JSON.stringify (4.x)
// produces that encoding/json rejects, both inside strings only: the "\v"
// escape becomes "\u000b", and raw control bytes (Godot escapes only \b \f
// \n \r \t, plus \v as above) become "\u00XX". Everything else, valid JSON included, passes
// through unchanged; the body is copied only when a rewrite is needed.
func godotJSONCompat(body []byte) []byte {
	var out []byte // nil until the first rewrite
	inStr, esc := false, false
	for i, c := range body {
		var repl string
		switch {
		case !inStr:
			inStr = c == '"'
		case esc:
			esc = false
			if c == 'v' {
				repl = "u000b" // the preceding backslash is already copied
			}
		case c == '\\':
			esc = true
		case c == '"':
			inStr = false
		case c < 0x20:
			repl = fmt.Sprintf("\\u%04x", c)
		}
		if repl == "" {
			if out != nil {
				out = append(out, c)
			}
			continue
		}
		if out == nil {
			out = make([]byte, i, len(body)+64)
			copy(out, body[:i])
		}
		out = append(out, repl...)
	}
	if out == nil {
		return body
	}
	return out
}
