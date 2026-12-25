package greeting

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	markdownLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	webAddress   = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	linePrefix   = regexp.MustCompile(`(?m)^\s*(?:#+|>|[-+*])\s+`)
	markdownMark = strings.NewReplacer("**", "", "__", "", "`", "", "*", "", "~~", "")
)

const surroundingQuotes = "\"'“”‘’«»„"

// SanitizeGreeting turns raw model output into one plain-text line of at most
// MaxRunes characters: no markdown, web addresses, control characters or
// surrounding quotes. Empty means there is nothing worth showing.
func SanitizeGreeting(raw string) string {
	s := strings.ToValidUTF8(raw, "")
	s = markdownLink.ReplaceAllString(s, "$1")
	s = webAddress.ReplaceAllString(s, "")
	s = linePrefix.ReplaceAllString(s, "")
	s = markdownMark.Replace(s)
	s = oneLine(s)
	s = strings.Trim(s, surroundingQuotes+" ")
	if !strings.ContainsFunc(s, unicode.IsLetter) {
		return ""
	}
	return clampRunes(s, MaxRunes)
}

// cleanContext prepares untrusted text (titles, chat) for the prompt: one
// line, no web addresses, and no emoji or symbols, which cost many tokens and
// tell a small model little.
func cleanContext(raw string, maxBytes int) string {
	s := strings.ToValidUTF8(raw, "")
	s = webAddress.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\ufe0f' || unicode.In(r, unicode.So, unicode.Sk) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(truncateBytes(oneLine(s), maxBytes))
}

// oneLine collapses all whitespace to single spaces and drops control and
// invisible formatting characters. The zero-width joiner stays, because
// compound emoji need it.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r != '\u200d' && !unicode.IsSpace(r) && unicode.In(r, unicode.C) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// clampRunes cuts s to at most limit runes, at a word boundary when one is
// near, and marks the cut with an ellipsis.
func clampRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)[:limit-1]
	for i := len(runes) - 1; i > limit*2/3; i-- {
		if runes[i] == ' ' {
			runes = runes[:i]
			break
		}
	}
	return strings.TrimRight(string(runes), " ,;:-") + "…"
}

// truncateBytes cuts s to at most limit bytes without splitting a rune.
func truncateBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
