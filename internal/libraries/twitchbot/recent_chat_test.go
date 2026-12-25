package twitchbot

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/api"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/botclient"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/greeting"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivekmiddleware"
)

func TestRecentChatOnlyWhileLive(t *testing.T) {
	b := &Bot{live: map[string]bool{}, recentChat: greeting.NewChatBuffer()}
	b.rememberRecentChat("alice", "before the stream")
	b.setLive("Alice", true)
	b.rememberRecentChat("Alice", "hello")
	if got := b.recentChat.Recent("alice"); !slices.Equal(got, []string{"hello"}) {
		t.Fatalf("live = %v", got)
	}
	b.setLive("alice", false)
	if got := b.recentChat.Recent("alice"); got != nil {
		t.Fatalf("offline = %v", got)
	}
}

func TestRecentChatDisabledByDefault(t *testing.T) {
	b := &Bot{live: map[string]bool{}}
	b.setLive("alice", true)
	b.rememberRecentChat("alice", "hello")
	b.setLive("alice", false)
}

// The real core-api client against the real route and HMAC middleware.
func TestRecentChatEndpointRoundTrip(t *testing.T) {
	key := strings.Repeat("ab", 32)
	t.Setenv("BOT_API_HMAC_KEY", key)
	b := &Bot{live: map[string]bool{"alice": true}, recentChat: greeting.NewChatBuffer()}
	b.rememberRecentChat("alice", "one")
	b.rememberRecentChat("alice", "two")

	e := echo.New()
	e.POST(api.PostBotRecentChat, newRecentChatEndpoint(b), nivekmiddleware.NewHMACMiddleware("BOT_API_HMAC_KEY"))
	srv := httptest.NewServer(e)
	defer srv.Close()

	client, err := botclient.NewClient(srv.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.RecentChat(context.Background(), "Alice"); err != nil || !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("alice = %v, %v", got, err)
	}
	if got, err := client.RecentChat(context.Background(), "nobody"); err != nil || len(got) != 0 {
		t.Errorf("nobody = %v, %v", got, err)
	}

	wrong, err := botclient.NewClient(srv.URL, strings.Repeat("cd", 32))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := wrong.RecentChat(context.Background(), "alice"); err == nil {
		t.Errorf("wrong key read %v", got)
	}
}
