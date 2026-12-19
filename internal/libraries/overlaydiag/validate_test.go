package overlaydiag

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	t.Run("valid upload is trimmed and redacted", func(t *testing.T) {
		got, err := Normalize(Upload{
			OverlayVersion: " 0.9.1 ",
			OS:             "Windows\t11",
			GodotVersion:   "4.5.stable",
			SentAt:         "2026-12-19T12:00:00Z",
			Logs:           "boot ok\nhello rsov_abcdef\n",
		})
		if err != nil {
			t.Fatalf("Normalize: %v", err)
		}
		if got.OverlayVersion != "0.9.1" || got.OS != "Windows 11" || got.GodotVersion != "4.5.stable" {
			t.Errorf("metadata = %+v", got)
		}
		want := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		if got.ClientSentAt == nil || !got.ClientSentAt.Equal(want) {
			t.Errorf("ClientSentAt = %v, want %v", got.ClientSentAt, want)
		}
		if got.Logs != "boot ok\nhello rsov_[REDACTED]\n" {
			t.Errorf("Logs = %q", got.Logs)
		}
	})

	t.Run("godot zone-less sent_at is UTC", func(t *testing.T) {
		got, err := Normalize(Upload{SentAt: "2026-12-19T12:00:00", Logs: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ClientSentAt == nil || got.ClientSentAt.Location() != time.UTC || got.ClientSentAt.Hour() != 12 {
			t.Errorf("ClientSentAt = %v", got.ClientSentAt)
		}
	})

	t.Run("metadata optional", func(t *testing.T) {
		got, err := Normalize(Upload{Logs: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if got.ClientSentAt != nil || got.OS != "" {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("redacted metadata stays within the column", func(t *testing.T) {
		got, err := Normalize(Upload{OverlayVersion: strings.Repeat("x", 54) + " rsov_ab", Logs: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if n := utf8.RuneCountInString(got.OverlayVersion); n > MaxOverlayVersionLen {
			t.Errorf("overlay_version is %d runes", n)
		}
		if strings.Contains(got.OverlayVersion, "rsov_ab") {
			t.Errorf("token survived: %q", got.OverlayVersion)
		}
	})

	t.Run("long log is truncated after redaction on a rune boundary", func(t *testing.T) {
		// Each "oauth:a " (8 bytes) becomes "oauth:[REDACTED] " (17 bytes).
		logs := strings.Repeat("oauth:a ", MaxRequestBytes/8-1) + "é"
		got, err := Normalize(Upload{Logs: logs})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Logs) > MaxStoredLogBytes {
			t.Errorf("stored log is %d bytes, cap %d", len(got.Logs), MaxStoredLogBytes)
		}
		if !strings.HasSuffix(got.Logs, truncatedMarker) || !utf8.ValidString(got.Logs) {
			t.Errorf("bad truncation, tail %q", got.Logs[len(got.Logs)-40:])
		}
	})

	t.Run("files are joined under redacted headers", func(t *testing.T) {
		schema := 1
		got, err := Normalize(Upload{
			Schema:  &schema,
			Trigger: "startup",
			Files: []LogFile{
				{Name: "godot.log", Content: "one\ntoken=abc"},
				{Name: "", Content: ""},
				{Name: "x\n=== fake ===\nrsov_secret.log", Content: "two\n"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "=== godot.log ===\none\ntoken=[REDACTED]\n" +
			"\n=== (unnamed) ===\n" +
			"\n=== x === fake === rsov_[REDACTED].log ===\ntwo\n"
		if got.Logs != want {
			t.Errorf("Logs = %q, want %q", got.Logs, want)
		}
		if got.UploadTrigger != "startup" {
			t.Errorf("trigger = %q", got.UploadTrigger)
		}
	})

	t.Run("unknown short trigger is kept", func(t *testing.T) {
		got, err := Normalize(Upload{Trigger: "crash", Logs: "x"})
		if err != nil || got.UploadTrigger != "crash" {
			t.Fatalf("got %q, %v", got.UploadTrigger, err)
		}
	})

	two := 2
	bad := []struct {
		name string
		up   Upload
		msg  string
	}{
		{"empty logs", Upload{Logs: ""}, "logs required"},
		{"blank logs", Upload{Logs: " \n\t "}, "logs required"},
		{"logs too big", Upload{Logs: strings.Repeat("a", MaxRequestBytes+1)}, "logs must be at most"},
		{"overlay_version too long", Upload{OverlayVersion: strings.Repeat("v", MaxOverlayVersionLen+1), Logs: "x"}, "overlay_version must be at most"},
		{"os too long", Upload{OS: strings.Repeat("o", MaxOSLen+1), Logs: "x"}, "os must be at most"},
		{"godot_version too long", Upload{GodotVersion: strings.Repeat("g", MaxGodotVersionLen+1), Logs: "x"}, "godot_version must be at most"},
		{"sent_at garbage", Upload{SentAt: "yesterday", Logs: "x"}, "sent_at must be an RFC 3339"},
		{"empty files", Upload{Files: []LogFile{}}, "logs required"},
		{"blank files", Upload{Files: []LogFile{{Name: "a", Content: "\n "}}}, "logs required"},
		{"too many files", Upload{Files: make([]LogFile, MaxLogFiles+1)}, "at most 10 entries"},
		{"file name too long", Upload{Files: []LogFile{{Name: strings.Repeat("n", MaxLogNameLen+1), Content: "x"}}}, "logs[0].name must be at most"},
		{"files too big", Upload{Files: []LogFile{{Name: "a", Content: strings.Repeat("a", MaxRequestBytes)}}}, "logs must be at most"},
		{"schema 2", Upload{Schema: &two, Logs: "x"}, "schema 2 is not supported"},
		{"trigger too long", Upload{Trigger: strings.Repeat("t", MaxTriggerLen+1), Logs: "x"}, "trigger must be at most"},
		{"sent_at too long", Upload{SentAt: strings.Repeat("1", MaxSentAtLen+1), Logs: "x"}, "sent_at must be at most"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Normalize(tc.up)
			var verr *ValidationError
			if !errors.As(err, &verr) || !errors.Is(err, ErrInvalidUpload) {
				t.Fatalf("err = %v, want ValidationError", err)
			}
			if !strings.Contains(verr.Msg, tc.msg) {
				t.Errorf("msg = %q, want it to contain %q", verr.Msg, tc.msg)
			}
		})
	}
}
