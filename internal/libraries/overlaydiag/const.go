// Package overlaydiag stores sanitized diagnostic logs uploaded by the
// ridiculous-stream-overlay desktop app ("Send diagnostics"), authenticated by
// the overlay's device token. Contract: docs/OVERLAY_DIAGNOSTICS.md.
package overlaydiag

import "time"

// TableOverlayDiagnostic holds one row per accepted upload.
const TableOverlayDiagnostic = "overlay_diagnostic"

// Request and field bounds. The overlay trims its log to fit; anything larger
// is refused rather than truncated so the client learns its limit.
const (
	// MaxRequestBytes bounds the whole request body (JSON envelope or
	// text/plain log). Larger bodies get 413. The overlay sends at most 160 Ki
	// characters of log; Godot's JSON.stringify writes non-ASCII as raw UTF-8
	// (up to 4 bytes a character) and escapes ASCII to at most 2 bytes, so its
	// largest body is about 640 KiB plus metadata. This stays below core-api's
	// global BodyLimit("1M") (1,000,000 bytes) so this handler, not the
	// middleware, answers an oversize upload.
	MaxRequestBytes = 960 << 10
	// MaxStoredLogBytes caps the stored log after server-side redaction.
	// Redaction markers can be longer than what they replace, so a log that
	// fit the request can grow; the excess is cut and marked.
	MaxStoredLogBytes = MaxRequestBytes
	// MaxOverlayVersionLen, MaxOSLen, MaxGodotVersionLen and MaxSentAtLen are
	// rune limits on the metadata fields (they match the column sizes).
	MaxOverlayVersionLen = 64
	MaxOSLen             = 128
	MaxGodotVersionLen   = 64
	MaxSentAtLen         = 64
	// MaxTriggerLen is the rune limit on trigger (the upload_trigger column).
	MaxTriggerLen = 32
	// MaxLogFiles bounds the entries in a "logs" array (the overlay sends at
	// most 3). MaxLogNameLen is the rune limit on each entry's name.
	MaxLogFiles   = 10
	MaxLogNameLen = 255
	// SchemaVersion is the only accepted "schema" value (omitting it is fine).
	SchemaVersion = 1
)

// Abuse control and retention.
const (
	// UploadsPerWindow uploads are accepted per device per RateWindow; more get
	// 429. A person pressing "Send diagnostics" needs one or two.
	UploadsPerWindow = 5
	RateWindow       = time.Hour
	// Retention is how long an upload is kept. Expired rows are deleted on
	// every accepted upload and once at core-api boot.
	Retention = 30 * 24 * time.Hour
	// MaxRowsPerDevice keeps only a device's newest uploads (at most
	// MaxRowsPerDevice * MaxStoredLogBytes of storage per device).
	MaxRowsPerDevice = 20
)

// unnamedLogFile is the header name for a logs entry with a blank name.
const unnamedLogFile = "(unnamed)"

// truncatedMarker ends a log cut to MaxStoredLogBytes.
const truncatedMarker = "\n[truncated by server]"

// Diagnostic is one stored upload. Only the overlay device id is kept to tie
// an upload to its sender (the owning user is reachable through
// overlay_device); the device token itself is never stored.
type Diagnostic struct {
	Id             int64      `db:"id,omitempty" json:"id"`
	DeviceId       int        `db:"device_id" json:"device_id"`
	OverlayVersion string     `db:"overlay_version" json:"overlay_version"`
	OS             string     `db:"os" json:"os"`
	GodotVersion   string     `db:"godot_version" json:"godot_version"`
	UploadTrigger  string     `db:"upload_trigger" json:"upload_trigger"`
	ClientSentAt   *time.Time `db:"client_sent_at" json:"client_sent_at,omitempty"`
	Logs           string     `db:"logs" json:"logs"`
	ReceivedAt     time.Time  `db:"received_at,omitempty" json:"received_at"`
}

// Upload is what the overlay sends, before validation and redaction. The log
// arrives either as Files (the overlay's "logs" array, one entry per log
// file) or as one Logs string (the older string form and text/plain); Files
// wins when it is non-nil.
type Upload struct {
	// Schema is the client's payload version; nil when omitted.
	Schema         *int
	OverlayVersion string
	OS             string
	GodotVersion   string
	Trigger        string
	SentAt         string
	Files          []LogFile
	Logs           string
}

// LogFile is one entry of the overlay's "logs" array: a log file's name (no
// path) and its already sanitized text.
type LogFile struct {
	Name    string
	Content string
}

// Receipt is returned for an accepted upload.
type Receipt struct {
	Id         int64     `json:"id"`
	ReceivedAt time.Time `json:"received_at"`
}
