package overlaydiag

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrInvalidUpload is wrapped by every validation failure. The wrapped message
// is client-safe and is returned in the 400 body.
var ErrInvalidUpload = errors.New("invalid diagnostics upload")

// ValidationError carries a client-facing reason for a rejected upload.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
func (e *ValidationError) Unwrap() error { return ErrInvalidUpload }

func invalid(format string, args ...any) error {
	return &ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// sentAtLayouts are the accepted sent_at forms. The second is what Godot's
// Time.get_datetime_string_from_system(true) returns (UTC, no zone suffix).
var sentAtLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05"}

// Normalize validates an upload and returns the row to store, with every text
// field passed through Sanitize. It does no I/O.
func Normalize(up Upload) (Diagnostic, error) {
	var out Diagnostic
	var err error
	if up.Schema != nil && *up.Schema != SchemaVersion {
		return Diagnostic{}, invalid("schema %d is not supported (want %d)", *up.Schema, SchemaVersion)
	}
	if out.OverlayVersion, err = metaField("overlay_version", up.OverlayVersion, MaxOverlayVersionLen); err != nil {
		return Diagnostic{}, err
	}
	if out.OS, err = metaField("os", up.OS, MaxOSLen); err != nil {
		return Diagnostic{}, err
	}
	if out.GodotVersion, err = metaField("godot_version", up.GodotVersion, MaxGodotVersionLen); err != nil {
		return Diagnostic{}, err
	}
	// Any short trigger is kept ("manual" and "startup" today), so a newer
	// overlay with another trigger is not refused.
	if out.UploadTrigger, err = metaField("trigger", up.Trigger, MaxTriggerLen); err != nil {
		return Diagnostic{}, err
	}

	sentAt := strings.TrimSpace(up.SentAt)
	if utf8.RuneCountInString(sentAt) > MaxSentAtLen {
		return Diagnostic{}, invalid("sent_at must be at most %d characters", MaxSentAtLen)
	}
	if sentAt != "" {
		t, ok := parseSentAt(sentAt)
		if !ok {
			return Diagnostic{}, invalid("sent_at must be an RFC 3339 timestamp")
		}
		out.ClientSentAt = &t
	}

	var logs string
	if up.Files != nil {
		if logs, err = joinFiles(up.Files); err != nil {
			return Diagnostic{}, err
		}
	} else {
		if len(up.Logs) > MaxRequestBytes {
			return Diagnostic{}, invalid("logs must be at most %d bytes", MaxRequestBytes)
		}
		logs = Sanitize(up.Logs)
		if strings.TrimSpace(logs) == "" {
			return Diagnostic{}, invalid("logs required")
		}
	}
	out.Logs = truncateUTF8(logs, MaxStoredLogBytes)
	return out, nil
}

// joinFiles validates the logs entries and joins them into one redacted text,
// each file under a "=== <name> ===" header line. Names and contents are
// redacted separately, so a pattern never matches across a file boundary, and
// names are flattened to one line so they cannot fake a header.
func joinFiles(files []LogFile) (string, error) {
	if len(files) == 0 {
		return "", invalid("logs required")
	}
	if len(files) > MaxLogFiles {
		return "", invalid("logs must have at most %d entries", MaxLogFiles)
	}
	total := 0
	for _, f := range files {
		total += len(f.Name) + len(f.Content)
	}
	if total > MaxRequestBytes {
		return "", invalid("logs must be at most %d bytes", MaxRequestBytes)
	}
	var b strings.Builder
	blank := true
	for i, f := range files {
		name := flatten(f.Name)
		if utf8.RuneCountInString(name) > MaxLogNameLen {
			return "", invalid("logs[%d].name must be at most %d characters", i, MaxLogNameLen)
		}
		name = Sanitize(name)
		if name == "" {
			name = unnamedLogFile
		}
		content := Sanitize(f.Content)
		if strings.TrimSpace(content) != "" {
			blank = false
		}
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("=== " + name + " ===\n")
		b.WriteString(content)
		if content != "" && !strings.HasSuffix(content, "\n") {
			b.WriteString("\n")
		}
	}
	if blank {
		return "", invalid("logs required")
	}
	return b.String(), nil
}

// metaField trims a metadata value, flattens control characters to spaces,
// checks its length and redacts it like the log.
func metaField(name, raw string, maxRunes int) (string, error) {
	v := flatten(raw)
	if utf8.RuneCountInString(v) > maxRunes {
		return "", invalid("%s must be at most %d characters", name, maxRunes)
	}
	v = Sanitize(v)
	// Redaction can lengthen the value; keep it within the column.
	if utf8.RuneCountInString(v) > maxRunes {
		v = string([]rune(v)[:maxRunes])
	}
	return v, nil
}

// flatten turns control characters (newlines included) into spaces and trims.
func flatten(raw string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw))
}

func parseSentAt(s string) (time.Time, bool) {
	for _, layout := range sentAtLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// truncateUTF8 cuts s to at most maxBytes (marker included) on a rune
// boundary.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes - len(truncatedMarker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedMarker
}
