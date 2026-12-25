// Package greeting writes the short personalised line shown next to the
// dashboard header greeting, using a small language model served locally by
// llama.cpp. It is off by default (GREETING_LLM_ENABLED).
//
// Everything is in memory: recent chat lives in the bot's ChatBuffer, finished
// greetings in core-api's Service. Nothing is written to the database.
package greeting

import (
	"strconv"
	"strings"
	"time"
)

const (
	// MaxRunes is the hard limit on a greeting, in characters (runes).
	MaxRunes = 150

	DefaultURL     = "http://127.0.0.1:8081"
	DefaultModel   = "Qwen2.5-0.5B-Instruct"
	DefaultTimeout = 20 * time.Second
	DefaultTTL     = 20 * time.Minute

	minTimeout = time.Second
	maxTimeout = 60 * time.Second
	minTTL     = 15 * time.Minute
	maxTTL     = 30 * time.Minute
)

// Config configures the greeting service. Build it with ParseConfig.
type Config struct {
	Enabled bool
	URL     string        // llama-server root, without /v1
	Model   string        // model name sent in the request
	APIKey  string        // bearer token for llama-server; empty sends none. Never log it.
	Timeout time.Duration // one generation request
	TTL     time.Duration // how long a greeting counts as fresh
}

// ParseConfig turns raw env values into a Config. It never fails: this is a
// cosmetic feature, so a typo turns it off or falls back to a default instead
// of stopping core-api. Timeout is kept within 1s-60s and TTL within 15m-30m.
func ParseConfig(enabled, url, model, apiKey, timeout, ttl string) Config {
	url = strings.TrimRight(strings.TrimSpace(url), "/")
	url = strings.TrimSuffix(url, "/v1")
	if url == "" {
		url = DefaultURL
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = DefaultModel
	}
	return Config{
		Enabled: ParseEnabled(enabled),
		URL:     url,
		Model:   model,
		APIKey:  strings.TrimSpace(apiKey),
		Timeout: parseDuration(timeout, DefaultTimeout, minTimeout, maxTimeout),
		TTL:     parseDuration(ttl, DefaultTTL, minTTL, maxTTL),
	}
}

// ParseEnabled reads GREETING_LLM_ENABLED. Anything but a true boolean is off.
func ParseEnabled(raw string) bool {
	on, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err == nil && on
}

func parseDuration(raw string, def, low, high time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	return min(max(d, low), high)
}
