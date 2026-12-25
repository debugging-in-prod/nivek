package greeting

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

const (
	// maxEntries bounds the per-channel cache; past it the oldest entry goes.
	maxEntries = 256
	// staleTTLs is how many TTLs old a greeting may get and still be served
	// while a replacement is made. Past that it describes an old stream.
	staleTTLs = 3
	// failureBackoff stops a down or overloaded model server from being called
	// on every page load.
	failureBackoff = time.Minute
	// contextTimeout bounds the Twitch and bot lookups before a generation.
	contextTimeout = 8 * time.Second
)

// ChannelReader looks up public channel details on Twitch
// (twitcheventsub.TwitchEventSubClient).
type ChannelReader interface {
	GetStream(ctx context.Context, broadcasterID string) (twitcheventsub.StreamInfo, error)
	GetChannelInfo(ctx context.Context, broadcasterID string) (twitcheventsub.ChannelInfo, error)
}

// ChatReader returns a live channel's buffered chat, oldest first
// (botclient.Client, reading the bot's ChatBuffer).
type ChatReader interface {
	RecentChat(ctx context.Context, login string) ([]string, error)
}

// Completer runs one model completion (LLMClient).
type Completer interface {
	Complete(ctx context.Context, system, user string) (string, error)
}

// Channel identifies whose greeting to serve.
type Channel struct {
	TwitchID string
	Login    string
	Name     string
}

// Result is the greeting API payload. Both fields are left out when the
// feature is off or the model is unreachable.
type Result struct {
	Greeting string `json:"greeting,omitempty"`
	// Pending means there is nothing to show yet but asking again in a few
	// seconds may help.
	Pending bool `json:"pending,omitempty"`
}

type entry struct {
	text        string
	generatedAt time.Time // of text
	touchedAt   time.Time // last attempt, for eviction
	retryAt     time.Time // no new attempt before this
}

// Service caches one greeting per channel and refreshes it in the background,
// one generation at a time across all channels. Safe for concurrent use. A nil
// *Service (feature off) returns an empty Result.
type Service struct {
	cfg      Config
	llm      Completer
	channels ChannelReader // nil: no Twitch details
	chat     ChatReader    // nil: no chat
	logf     func(format string, args ...any)
	now      func() time.Time

	mu      sync.Mutex
	entries map[string]*entry // by Twitch id
	busy    bool              // a refresh goroutine is running
}

// NewService returns nil when the feature is disabled. channels and chat may be
// nil; logf receives background failures.
func NewService(cfg Config, llm Completer, channels ChannelReader, chat ChatReader, logf func(string, ...any)) *Service {
	if !cfg.Enabled {
		return nil
	}
	return &Service{
		cfg:      cfg,
		llm:      llm,
		channels: channels,
		chat:     chat,
		logf:     logf,
		now:      time.Now,
		entries:  make(map[string]*entry),
	}
}

// Get returns the cached greeting at once and never waits for the model. When
// the greeting is missing or older than the TTL it starts a background
// refresh, unless one is already running (for any channel). Refreshes aren't
// queued: the next Get tries again.
func (s *Service) Get(ch Channel) Result {
	if s == nil || ch.TwitchID == "" {
		return Result{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	var res Result
	if e := s.entries[ch.TwitchID]; e != nil {
		age := now.Sub(e.generatedAt)
		if age < staleTTLs*s.cfg.TTL {
			res.Greeting = e.text
		}
		if (e.text != "" && age < s.cfg.TTL) || now.Before(e.retryAt) {
			return res
		}
	}
	if !s.busy {
		s.busy = true
		go s.refresh(ch)
	}
	res.Pending = res.Greeting == ""
	return res
}

func (s *Service) refresh(ch Channel) {
	var text string
	err := errors.New("refresh panicked")
	defer func() {
		if r := recover(); r != nil {
			s.logf("[Greeting] refresh panic: %v", r)
		}
		s.finish(ch, text, err)
	}()
	text, err = s.generate(ch)
}

// finish stores the outcome and frees the single refresh slot. A failure keeps
// the previous greeting.
func (s *Service) finish(ch Channel, text string, err error) {
	if err != nil {
		s.logf("[Greeting] refresh for %s: %v", ch.TwitchID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy = false
	now := s.now()
	e := s.entries[ch.TwitchID]
	if e == nil {
		if len(s.entries) >= maxEntries {
			s.evictOldestLocked()
		}
		e = &entry{}
		s.entries[ch.TwitchID] = e
	}
	e.touchedAt = now
	if err != nil {
		e.retryAt = now.Add(failureBackoff)
		return
	}
	e.text, e.generatedAt, e.retryAt = text, now, time.Time{}
}

func (s *Service) evictOldestLocked() {
	var oldestID string
	var oldest time.Time
	for id, e := range s.entries {
		if oldestID == "" || e.touchedAt.Before(oldest) {
			oldestID, oldest = id, e.touchedAt
		}
	}
	delete(s.entries, oldestID)
}

func (s *Service) generate(ch Channel) (string, error) {
	details := s.collect(ch)
	if details.empty() {
		return "", errors.New("no channel info or chat to write about")
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Timeout)
	defer cancel()
	raw, err := s.llm.Complete(ctx, systemPrompt, userPrompt(details))
	if err != nil {
		return "", err
	}
	text := SanitizeGreeting(raw)
	if text == "" {
		return "", errors.New("model returned no usable text")
	}
	return text, nil
}

// collect gathers what is known about the channel. Each source is optional: a
// failed lookup is logged and left out. Chat is skipped when Twitch says the
// channel is offline, so an offline greeting uses the channel info alone.
func (s *Service) collect(ch Channel) Context {
	ctx, cancel := context.WithTimeout(context.Background(), contextTimeout)
	defer cancel()

	out := Context{Name: ch.Name}
	if s.channels != nil {
		if stream, err := s.channels.GetStream(ctx, ch.TwitchID); err != nil {
			s.logf("[Greeting] stream status for %s: %v", ch.TwitchID, err)
		} else if stream.Live {
			out.Status = "live"
		} else {
			out.Status = "offline"
		}
		if info, err := s.channels.GetChannelInfo(ctx, ch.TwitchID); err != nil {
			s.logf("[Greeting] channel info for %s: %v", ch.TwitchID, err)
		} else {
			out.Title, out.Game = info.Title, info.GameName
		}
	}
	if s.chat != nil && ch.Login != "" && out.Status != "offline" {
		chat, err := s.chat.RecentChat(ctx, ch.Login)
		if err != nil {
			s.logf("[Greeting] recent chat for %s: %v", ch.TwitchID, err)
		}
		out.Chat = chat
	}
	return out
}
