package greeting

import (
	"strings"
	"sync"
	"time"
)

const (
	// ChatBufferSize is how many recent chat messages are kept per channel.
	ChatBufferSize = 8
	// chatMaxChannels bounds the buffer; past it the quietest channel goes.
	chatMaxChannels = 200
	// chatMaxBytes caps one stored message (Twitch allows 500 characters).
	chatMaxBytes = 200
	// chatMaxAge is how old a message may be and still count as recent.
	chatMaxAge = 30 * time.Minute
)

type chatLine struct {
	text string
	at   time.Time
}

// chatRing holds one channel's last ChatBufferSize messages. next is the slot
// the next message overwrites.
type chatRing struct {
	lines [ChatBufferSize]chatLine
	next  int
	last  time.Time
}

// ChatBuffer keeps the last few chat messages per channel in memory only, with
// no chatter names. Safe for concurrent use. A nil *ChatBuffer (feature off)
// ignores everything.
type ChatBuffer struct {
	now func() time.Time

	mu       sync.Mutex
	channels map[string]*chatRing // by lowercased login
}

func NewChatBuffer() *ChatBuffer {
	return &ChatBuffer{now: time.Now, channels: make(map[string]*chatRing)}
}

// Record stores one message. Chat commands ("!...") are skipped: they say
// nothing about the conversation.
func (b *ChatBuffer) Record(login, text string) {
	if b == nil {
		return
	}
	text = strings.TrimSpace(text)
	if login == "" || text == "" || strings.HasPrefix(text, "!") {
		return
	}
	// Clone so a truncated line doesn't pin the whole message.
	text = strings.Clone(truncateBytes(text, chatMaxBytes))
	login = strings.ToLower(login)

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	ring := b.channels[login]
	if ring == nil {
		if len(b.channels) >= chatMaxChannels {
			b.evictQuietestLocked()
		}
		ring = &chatRing{}
		b.channels[login] = ring
	}
	ring.lines[ring.next] = chatLine{text: text, at: now}
	ring.next = (ring.next + 1) % ChatBufferSize
	ring.last = now
}

// Recent returns the channel's messages from the last chatMaxAge, oldest
// first.
func (b *ChatBuffer) Recent(login string) []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ring := b.channels[strings.ToLower(login)]
	if ring == nil {
		return nil
	}
	cutoff := b.now().Add(-chatMaxAge)
	var out []string
	for i := range ChatBufferSize {
		line := ring.lines[(ring.next+i)%ChatBufferSize]
		if line.text != "" && !line.at.Before(cutoff) {
			out = append(out, line.text)
		}
	}
	return out
}

// Drop forgets a channel (stream over, or the bot left).
func (b *ChatBuffer) Drop(login string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.channels, strings.ToLower(login))
}

func (b *ChatBuffer) evictQuietestLocked() {
	var quietest string
	var oldest time.Time
	for login, ring := range b.channels {
		if quietest == "" || ring.last.Before(oldest) {
			quietest, oldest = login, ring.last
		}
	}
	delete(b.channels, quietest)
}
