package overlaytwitch

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	userIDPattern   = regexp.MustCompile(`^[0-9]{1,20}$`)
	loginPattern    = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
	rewardIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

	announcementColors = map[string]bool{
		"primary": true, "blue": true, "green": true, "orange": true, "purple": true,
	}
)

func validUserID(field, id string) error {
	if !userIDPattern.MatchString(id) {
		return invalid(field + " must be a numeric Twitch user id")
	}
	return nil
}

// normalizeLogin accepts a login as a person types it: "@Name " is "name".
func normalizeLogin(login string) (string, error) {
	login = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(login), "@"))
	if !loginPattern.MatchString(login) {
		return "", invalid("login must be a Twitch username")
	}
	return login, nil
}

// chatLine makes text safe to post as one chat line, by the same rules as the
// bot's own replies (twitchbot.sanitizeChatReply, which core-api cannot
// import): overlay messages contain viewer text, so it must never start a
// chat command. Control characters and whitespace runs become one space,
// leading '/' and '.' go, and the result is cut to MaxMessageLen runes.
func chatLine(s string) (string, error) {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		return r == '/' || r == '.' || unicode.IsSpace(r)
	})
	if s == "" {
		return "", invalid("message is empty")
	}
	if r := []rune(s); len(r) > MaxMessageLen {
		s = strings.TrimRightFunc(string(r[:MaxMessageLen-1]), unicode.IsSpace) + "…"
	}
	return s, nil
}
