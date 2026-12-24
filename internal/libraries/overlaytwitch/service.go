package overlaytwitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
)

// NivekOverlayTwitchService calls Twitch as a broadcaster. userID is always
// the local user the overlay's device token belongs to. Failures the overlay
// should hear about are *Error; anything else is internal.
type NivekOverlayTwitchService interface {
	// SaveGrant stores the token pair from a sign-in, replacing any earlier
	// one.
	SaveGrant(ctx context.Context, userID int, g Grant) error

	// GetUser looks a user up by id or by login; exactly one must be set.
	GetUser(ctx context.Context, userID int, id, login string) (User, error)
	GetUserColor(ctx context.Context, userID int, id string) (UserColor, error)
	// GetLiveStreams returns the live streams among up to MaxStreamIDs user
	// ids. Offline users are simply absent.
	GetLiveStreams(ctx context.Context, userID int, ids []string) ([]Stream, error)

	// SendChat posts as the broadcaster, in channelID's chat or, when it is
	// "", in their own.
	SendChat(ctx context.Context, userID int, message, channelID string) (SentMessage, error)
	// SendAnnouncement posts in the broadcaster's own chat. "" is primary.
	SendAnnouncement(ctx context.Context, userID int, message, color string) (SentAnnouncement, error)

	SendShoutout(ctx context.Context, userID int, toBroadcasterID string) error
	StartRaid(ctx context.Context, userID int, toBroadcasterID string) (Raid, error)
	// SetTitle changes the stream title and returns it as set.
	SetTitle(ctx context.Context, userID int, title string) (string, error)

	ListRewards(ctx context.Context, userID int, onlyManageable bool) ([]Reward, error)
	UpdateReward(ctx context.Context, userID int, rewardID string, update RewardUpdate) (Reward, error)
}

// Config is the Twitch application the tokens belong to. The URLs and Now
// default to production; tests override them.
type Config struct {
	ClientID     string
	ClientSecret string
	HelixURL     string
	TokenURL     string
	Now          func() time.Time
}

type nivekOverlayTwitchServiceImpl struct {
	store  Store
	sealer *sealer // nil without a client secret; every call then fails
	twitch *twitchClient
	locks  *overlayrelay.KeyedMutex
	logger logrus.FieldLogger
	now    func() time.Time
}

// NewService builds the production service over Postgres. Build one per
// process: it serialises token refreshes in memory.
func NewService(svc nivek.NivekService, cfg Config) NivekOverlayTwitchService {
	return NewServiceWithStore(NewStore(svc.Postgres().GetDefaultConnection()), svc.Logger(), cfg)
}

// NewServiceWithStore is NewService over any Store.
func NewServiceWithStore(store Store, logger logrus.FieldLogger, cfg Config) NivekOverlayTwitchService {
	if cfg.HelixURL == "" {
		cfg.HelixURL = defaultHelixURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = defaultTokenURL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	seal, err := newSealer(cfg.ClientSecret)
	if err != nil {
		logger.Errorf("[OverlayTwitch] disabled: %v", err)
	}
	return &nivekOverlayTwitchServiceImpl{
		store:  store,
		sealer: seal,
		twitch: &twitchClient{
			clientID:     cfg.ClientID,
			clientSecret: cfg.ClientSecret,
			helixURL:     cfg.HelixURL,
			tokenURL:     cfg.TokenURL,
			http:         &http.Client{Timeout: httpTimeout},
			now:          cfg.Now,
		},
		locks:  overlayrelay.NewKeyedMutex(),
		logger: logger,
		now:    cfg.Now,
	}
}

func (s *nivekOverlayTwitchServiceImpl) GetUser(ctx context.Context, userID int, id, login string) (User, error) {
	query := url.Values{}
	switch {
	case (id == "") == (login == ""):
		return User{}, invalid("send either id or login")
	case id != "":
		if err := validUserID("id", id); err != nil {
			return User{}, err
		}
		query.Set("id", id)
	default:
		name, err := normalizeLogin(login)
		if err != nil {
			return User{}, err
		}
		query.Set("login", name)
	}

	var out struct {
		Data []User `json:"data"`
	}
	err := s.withToken(ctx, userID, "", func(sess session) error {
		return s.twitch.do(ctx, sess, http.MethodGet, "/users", query, nil, &out)
	})
	if err != nil {
		return User{}, err
	}
	if len(out.Data) == 0 {
		return User{}, &Error{Code: CodeUserNotFound, Message: "no such Twitch user"}
	}
	return out.Data[0], nil
}

func (s *nivekOverlayTwitchServiceImpl) GetUserColor(ctx context.Context, userID int, id string) (UserColor, error) {
	if err := validUserID("user_id", id); err != nil {
		return UserColor{}, err
	}
	var out struct {
		Data []UserColor `json:"data"`
	}
	err := s.withToken(ctx, userID, "", func(sess session) error {
		return s.twitch.do(ctx, sess, http.MethodGet, "/chat/color", url.Values{"user_id": {id}}, nil, &out)
	})
	if err != nil {
		return UserColor{}, err
	}
	if len(out.Data) == 0 {
		return UserColor{}, &Error{Code: CodeUserNotFound, Message: "no such Twitch user"}
	}
	return out.Data[0], nil
}

func (s *nivekOverlayTwitchServiceImpl) GetLiveStreams(ctx context.Context, userID int, ids []string) ([]Stream, error) {
	if len(ids) == 0 || len(ids) > MaxStreamIDs {
		return nil, invalid(fmt.Sprintf("send 1 to %d user_id parameters", MaxStreamIDs))
	}
	for _, id := range ids {
		if err := validUserID("user_id", id); err != nil {
			return nil, err
		}
	}
	// One user has at most one live stream, so a page of MaxStreamIDs always
	// holds them all.
	query := url.Values{"user_id": ids, "type": {"live"}, "first": {strconv.Itoa(MaxStreamIDs)}}
	var out struct {
		Data []Stream `json:"data"`
	}
	err := s.withToken(ctx, userID, "", func(sess session) error {
		return s.twitch.do(ctx, sess, http.MethodGet, "/streams", query, nil, &out)
	})
	if err != nil {
		return nil, err
	}
	if out.Data == nil {
		return []Stream{}, nil
	}
	return out.Data, nil
}

func (s *nivekOverlayTwitchServiceImpl) SendChat(ctx context.Context, userID int, message, channelID string) (SentMessage, error) {
	line, err := chatLine(message)
	if err != nil {
		return SentMessage{}, err
	}
	if channelID != "" {
		if err := validUserID("broadcaster_id", channelID); err != nil {
			return SentMessage{}, err
		}
	}
	var out struct {
		Data []struct {
			MessageID  string `json:"message_id"`
			IsSent     bool   `json:"is_sent"`
			DropReason *struct {
				Message string `json:"message"`
			} `json:"drop_reason"`
		} `json:"data"`
	}
	err = s.withToken(ctx, userID, ScopeChatWrite, func(sess session) error {
		target := channelID
		if target == "" {
			target = sess.twitchUserID
		}
		return s.twitch.do(ctx, sess, http.MethodPost, "/chat/messages", nil, map[string]string{
			"broadcaster_id": target,
			"sender_id":      sess.twitchUserID,
			"message":        line,
		}, &out)
	})
	if err != nil {
		return SentMessage{}, err
	}
	if len(out.Data) == 0 {
		return SentMessage{}, unavailable(errors.New("helix chat response had no data"))
	}
	res := out.Data[0]
	if !res.IsSent {
		// Twitch answers 200 for a message it then drops (AutoMod, slow mode,
		// duplicate, ban).
		reason := "Twitch dropped the message"
		if res.DropReason != nil && res.DropReason.Message != "" {
			reason = safeMessage(res.DropReason.Message, "")
		}
		return SentMessage{}, &Error{Code: CodeMessageDropped, Message: reason}
	}
	return SentMessage{MessageID: res.MessageID, Message: line}, nil
}

func (s *nivekOverlayTwitchServiceImpl) SendAnnouncement(ctx context.Context, userID int, message, color string) (SentAnnouncement, error) {
	line, err := chatLine(message)
	if err != nil {
		return SentAnnouncement{}, err
	}
	color = strings.ToLower(strings.TrimSpace(color))
	if color == "" {
		color = "primary"
	}
	if !announcementColors[color] {
		return SentAnnouncement{}, invalid("color must be primary, blue, green, orange or purple")
	}
	err = s.withToken(ctx, userID, ScopeAnnouncements, func(sess session) error {
		query := url.Values{"broadcaster_id": {sess.twitchUserID}, "moderator_id": {sess.twitchUserID}}
		return s.twitch.do(ctx, sess, http.MethodPost, "/chat/announcements", query,
			map[string]string{"message": line, "color": color}, nil)
	})
	if err != nil {
		return SentAnnouncement{}, err
	}
	return SentAnnouncement{Message: line, Color: color}, nil
}

func (s *nivekOverlayTwitchServiceImpl) SendShoutout(ctx context.Context, userID int, toBroadcasterID string) error {
	if err := validUserID("to_broadcaster_id", toBroadcasterID); err != nil {
		return err
	}
	return s.withToken(ctx, userID, ScopeShoutouts, func(sess session) error {
		query := url.Values{
			"from_broadcaster_id": {sess.twitchUserID},
			"to_broadcaster_id":   {toBroadcasterID},
			"moderator_id":        {sess.twitchUserID},
		}
		return s.twitch.do(ctx, sess, http.MethodPost, "/chat/shoutouts", query, nil, nil)
	})
}

func (s *nivekOverlayTwitchServiceImpl) StartRaid(ctx context.Context, userID int, toBroadcasterID string) (Raid, error) {
	if err := validUserID("to_broadcaster_id", toBroadcasterID); err != nil {
		return Raid{}, err
	}
	var out struct {
		Data []struct {
			CreatedAt string `json:"created_at"`
		} `json:"data"`
	}
	err := s.withToken(ctx, userID, ScopeRaids, func(sess session) error {
		query := url.Values{"from_broadcaster_id": {sess.twitchUserID}, "to_broadcaster_id": {toBroadcasterID}}
		return s.twitch.do(ctx, sess, http.MethodPost, "/raids", query, nil, &out)
	})
	if err != nil {
		return Raid{}, err
	}
	raid := Raid{ToBroadcasterID: toBroadcasterID}
	if len(out.Data) > 0 {
		raid.CreatedAt = out.Data[0].CreatedAt
	}
	return raid, nil
}

func (s *nivekOverlayTwitchServiceImpl) SetTitle(ctx context.Context, userID int, title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n == 0 || n > MaxTitleLen {
		return "", invalid(fmt.Sprintf("title must be 1 to %d characters", MaxTitleLen))
	}
	err := s.withToken(ctx, userID, ScopeBroadcast, func(sess session) error {
		query := url.Values{"broadcaster_id": {sess.twitchUserID}}
		return s.twitch.do(ctx, sess, http.MethodPatch, "/channels", query, map[string]string{"title": title}, nil)
	})
	if err != nil {
		return "", err
	}
	return title, nil
}

func (s *nivekOverlayTwitchServiceImpl) ListRewards(ctx context.Context, userID int, onlyManageable bool) ([]Reward, error) {
	var out struct {
		Data []Reward `json:"data"`
	}
	err := s.withToken(ctx, userID, ScopeRedemptionsRead, func(sess session) error {
		query := url.Values{
			"broadcaster_id":          {sess.twitchUserID},
			"only_manageable_rewards": {strconv.FormatBool(onlyManageable)},
		}
		return s.twitch.do(ctx, sess, http.MethodGet, "/channel_points/custom_rewards", query, nil, &out)
	})
	if err != nil {
		return nil, err
	}
	if out.Data == nil {
		return []Reward{}, nil
	}
	return out.Data, nil
}

func (s *nivekOverlayTwitchServiceImpl) UpdateReward(ctx context.Context, userID int, rewardID string, update RewardUpdate) (Reward, error) {
	if !rewardIDPattern.MatchString(rewardID) {
		return Reward{}, invalid("invalid reward id")
	}
	if update.IsEnabled == nil && update.Title == nil {
		return Reward{}, invalid("send is_enabled, title or both")
	}
	if update.Title != nil {
		title := strings.TrimSpace(*update.Title)
		if n := utf8.RuneCountInString(title); n == 0 || n > MaxRewardTitleLen {
			return Reward{}, invalid(fmt.Sprintf("title must be 1 to %d characters", MaxRewardTitleLen))
		}
		update.Title = &title
	}
	var out struct {
		Data []Reward `json:"data"`
	}
	err := s.withToken(ctx, userID, ScopeRedemptionsManage, func(sess session) error {
		query := url.Values{"broadcaster_id": {sess.twitchUserID}, "id": {rewardID}}
		return s.twitch.do(ctx, sess, http.MethodPatch, "/channel_points/custom_rewards", query, update, &out)
	})
	if err != nil {
		// Twitch lets only the application that created a reward change it.
		// Its other 403 is a broadcaster without affiliate status.
		var te *Error
		if errors.As(err, &te) && te.Code == CodeForbidden && !strings.Contains(strings.ToLower(te.Message), "affiliate") {
			te.Code = CodeRewardNotManageable
		}
		return Reward{}, err
	}
	if len(out.Data) == 0 {
		return Reward{}, unavailable(errors.New("helix reward response had no data"))
	}
	return out.Data[0], nil
}
