package twitchbot

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/hangman"
)

// fakeAutoShoutAPI serves GetAutoShoutChattersForChannel (failing while fail
// is set), and accepts shout-count increments and hangman pushes. Any other
// method panics via the nil embedded interface.
type fakeAutoShoutAPI struct {
	api.CoreAPIClient
	fail     atomic.Bool
	chatters []string
}

func (f *fakeAutoShoutAPI) GetAutoShoutChattersForChannel(*string) ([]string, error) {
	if f.fail.Load() {
		return nil, errors.New("core-api down")
	}
	return slices.Clone(f.chatters), nil
}

func (f *fakeAutoShoutAPI) IncrementAutoShoutCount(int, string) error { return nil }

func (f *fakeAutoShoutAPI) PushHangmanGameState(*hangman.Game, string) error { return nil }

// autoShoutList returns a copy of channel's stored list and whether it is
// present, read under autoShoutMu.
func autoShoutList(b *Bot, channel string) ([]string, bool) {
	b.autoShoutMu.Lock()
	defer b.autoShoutMu.Unlock()
	list, ok := b.autoShout[channel]
	return slices.Clone(list), ok
}

// hangmanGameCopy returns a snapshot of channel's game (nil if none), read
// under hangmanMu.
func hangmanGameCopy(b *Bot, channel string) *hangman.Game {
	b.hangmanMu.Lock()
	defer b.hangmanMu.Unlock()
	if g := b.hangmanGames[channel]; g != nil {
		return snapshotGame(g)
	}
	return nil
}

// TestAutoShoutAndHangmanConcurrentAccess drives both maps from many
// goroutines at once (fetches, shoutouts and removals, hangman games and
// guesses, plus readers) across several channels and within one channel.
// Run with -race: the unlocked maps this replaced fail it.
func TestAutoShoutAndHangmanConcurrentAccess(t *testing.T) {
	t.Parallel()
	fake := &fakeAutoShoutAPI{chatters: []string{"alice", "bob", "carol", "dave"}}
	b := &Bot{
		coreAPI:      fake,
		sayQueue:     make(chan sayRequest, 1024),
		autoShout:    map[string][]string{},
		hangmanGames: map[string]*hangman.Game{},
	}
	channels := []string{"chan0", "chan1", "chan2"}

	var wg sync.WaitGroup
	for i := range 8 {
		for _, ch := range channels {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id, login := ch+"-id", ch
				b.fetchAutoShoutChatters(&id, &login)
				for _, who := range fake.chatters {
					b.maybeAutoShout(ch, id, who, who)
				}
				_, _ = autoShoutList(b, ch)
			}()
			wg.Add(1)
			go func() {
				defer wg.Done()
				msg := &chatMessageEvent{BroadcasterUserId: ch + "-id", BroadcasterUserLogin: ch}
				for _, text := range []string{"!hangman", "!hangman e", "!hangman a", fmt.Sprintf("!hangman %c", 'b'+i), "!hangman"} {
					msg.Message.Text = text
					b.handleHangmanCommand(msg)
					_ = hangmanGameCopy(b, ch)
				}
			}()
		}
	}
	wg.Wait()

	for _, ch := range channels {
		if _, ok := autoShoutList(b, ch); !ok {
			t.Errorf("%s: auto-shout list missing after fetches", ch)
		}
		if hangmanGameCopy(b, ch) == nil {
			t.Errorf("%s: no hangman game after !hangman", ch)
		}
	}
}

// TestAutoShoutShoutsOnceAndRemoves checks the unlock-shout-relock flow keeps
// today's behaviour: a listed chatter is announced once and then dropped.
func TestAutoShoutShoutsOnceAndRemoves(t *testing.T) {
	t.Parallel()
	b := &Bot{
		coreAPI:   &fakeAutoShoutAPI{},
		sayQueue:  make(chan sayRequest, 8),
		autoShout: map[string][]string{"chan": {"alice", "bob"}},
	}
	b.maybeAutoShout("chan", "1", "alice", "alice")
	b.maybeAutoShout("chan", "1", "alice", "alice")
	b.maybeAutoShout("chan", "1", "zed", "zed")

	if got := drainSay(b); len(got) != 1 {
		t.Errorf("shouts = %q, want exactly one", got)
	}
	if list, _ := autoShoutList(b, "chan"); !slices.Equal(list, []string{"bob"}) {
		t.Errorf("list = %q, want [bob]", list)
	}
	// Removing a chatter who is no longer listed is a no-op.
	b.removeAutoShout("chan", "alice")
	b.removeAutoShout("gone", "alice")
}

// TestFetchAutoShoutFailureNotStored checks a failed fetch leaves the map as
// it was (no entry added, existing list kept) and a later success stores.
func TestFetchAutoShoutFailureNotStored(t *testing.T) {
	t.Parallel()
	fake := &fakeAutoShoutAPI{chatters: []string{"alice"}}
	fake.fail.Store(true)
	b := &Bot{
		coreAPI:   fake,
		autoShout: map[string][]string{"old": {"bob"}},
	}

	id, login := "1", "new"
	b.fetchAutoShoutChatters(&id, &login)
	if _, ok := autoShoutList(b, "new"); ok {
		t.Fatal("failed fetch stored an entry for new")
	}
	oldID, oldLogin := "2", "old"
	b.fetchAutoShoutChatters(&oldID, &oldLogin)
	if list, ok := autoShoutList(b, "old"); !ok || !slices.Equal(list, []string{"bob"}) {
		t.Fatalf("failed fetch changed old = %q (present %v), want [bob]", list, ok)
	}

	fake.fail.Store(false)
	b.fetchAutoShoutChatters(&id, &login)
	if list, ok := autoShoutList(b, "new"); !ok || !slices.Equal(list, []string{"alice"}) {
		t.Fatalf("retry stored %q (present %v), want [alice]", list, ok)
	}
	b.fetchAutoShoutChatters(&oldID, &oldLogin)
	if list, _ := autoShoutList(b, "old"); !slices.Equal(list, []string{"alice"}) {
		t.Fatalf("retry for old stored %q, want [alice]", list)
	}

	// A bare &Bot{} (nil map) stores on success instead of panicking.
	bare := &Bot{coreAPI: fake}
	bare.fetchAutoShoutChatters(&id, &login)
	if _, ok := autoShoutList(bare, "new"); !ok {
		t.Fatal("success on nil map not stored")
	}
}
