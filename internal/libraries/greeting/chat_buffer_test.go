package greeting

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func newTestBuffer() (*ChatBuffer, *time.Time) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	b := NewChatBuffer()
	b.now = func() time.Time { return now }
	return b, &now
}

func TestChatBufferKeepsNewestPerChannel(t *testing.T) {
	t.Parallel()
	b, _ := newTestBuffer()
	for i := range ChatBufferSize + 3 {
		b.Record("Alice", fmt.Sprintf("m%d", i))
	}
	b.Record("bob", "hi")
	want := []string{"m3", "m4", "m5", "m6", "m7", "m8", "m9", "m10"}
	if got := b.Recent("alice"); !slices.Equal(got, want) {
		t.Errorf("alice = %v, want %v", got, want)
	}
	if got := b.Recent("BOB"); !slices.Equal(got, []string{"hi"}) {
		t.Errorf("bob = %v", got)
	}
	b.Drop("ALICE")
	if got := b.Recent("alice"); got != nil {
		t.Errorf("after drop = %v", got)
	}
}

func TestChatBufferSkipsAndTruncates(t *testing.T) {
	t.Parallel()
	b, _ := newTestBuffer()
	b.Record("a", "!slots 25")
	b.Record("a", "   ")
	b.Record("", "x")
	if got := b.Recent("a"); got != nil {
		t.Errorf("kept %v", got)
	}
	b.Record("a", strings.Repeat("日", 500))
	if got := b.Recent("a")[0]; len(got) > chatMaxBytes || !utf8.ValidString(got) {
		t.Errorf("stored %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestChatBufferForgetsOldMessages(t *testing.T) {
	t.Parallel()
	b, now := newTestBuffer()
	b.Record("a", "old")
	*now = now.Add(chatMaxAge)
	b.Record("a", "new")
	*now = now.Add(time.Second)
	if got := b.Recent("a"); !slices.Equal(got, []string{"new"}) {
		t.Errorf("got %v", got)
	}
}

func TestChatBufferBoundsChannels(t *testing.T) {
	t.Parallel()
	b, now := newTestBuffer()
	for i := range chatMaxChannels + 1 {
		b.Record(fmt.Sprintf("c%d", i), "hi")
		*now = now.Add(time.Millisecond)
	}
	if len(b.channels) != chatMaxChannels {
		t.Errorf("%d channels, want %d", len(b.channels), chatMaxChannels)
	}
	if b.Recent("c0") != nil || b.Recent("c1") == nil {
		t.Error("the quietest channel should be the one evicted")
	}
}

func TestNilChatBuffer(t *testing.T) {
	t.Parallel()
	var b *ChatBuffer
	b.Record("a", "hi")
	b.Drop("a")
	if b.Recent("a") != nil {
		t.Error("nil buffer returned messages")
	}
}
