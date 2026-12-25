package greeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/twitcheventsub"
)

var alice = Channel{TwitchID: "1", Login: "alice", Name: "Alice"}

// fakeLLM is an OpenAI-compatible server. Requests block while gate is non-nil
// and open.
type fakeLLM struct {
	*httptest.Server
	calls, inFlight, maxInFlight atomic.Int32

	mu      sync.Mutex
	reply   string
	status  int
	gate    chan struct{}
	prompts []string
}

func newFakeLLM(t *testing.T) *fakeLLM {
	t.Helper()
	f := &fakeLLM{reply: "Welcome back!", status: http.StatusOK}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		n := f.inFlight.Add(1)
		defer f.inFlight.Add(-1)
		for old := f.maxInFlight.Load(); n > old && !f.maxInFlight.CompareAndSwap(old, n); old = f.maxInFlight.Load() {
		}
		var req completionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != "/v1/chat/completions" || req.Model != "test-model" || len(req.Messages) != 2 {
			t.Errorf("bad request: %s %s %+v err=%v", r.Method, r.URL.Path, req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.prompts = append(f.prompts, req.Messages[1].Content)
		reply, status, gate := f.reply, f.status, f.gate
		f.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(completionResponse{Choices: []struct {
			Message completionMessage `json:"message"`
		}{{Message: completionMessage{Role: "assistant", Content: reply}}}})
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLLM) set(reply string, status int, gate chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply, f.status, f.gate = reply, status, gate
}

type fakeTwitch struct {
	live bool
	err  error
}

func (f fakeTwitch) GetStream(context.Context, string) (twitcheventsub.StreamInfo, error) {
	return twitcheventsub.StreamInfo{Live: f.live}, f.err
}

func (f fakeTwitch) GetChannelInfo(context.Context, string) (twitcheventsub.ChannelInfo, error) {
	if f.err != nil {
		return twitcheventsub.ChannelInfo{}, f.err
	}
	return twitcheventsub.ChannelInfo{Title: "Building a fort", GameName: "Dwarf Fortress"}, nil
}

type fakeChat struct {
	lines []string
	err   error
	calls atomic.Int32
}

func (f *fakeChat) RecentChat(context.Context, string) ([]string, error) {
	f.calls.Add(1)
	return f.lines, f.err
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestService(t *testing.T, llm *fakeLLM, channels ChannelReader, chat ChatReader) (*Service, *clock) {
	t.Helper()
	cfg := Config{Enabled: true, URL: llm.URL, Model: "test-model", Timeout: 5 * time.Second, TTL: 20 * time.Minute}
	s := NewService(cfg, NewLLMClient(cfg.URL, cfg.Model, "", cfg.Timeout), channels, chat, func(string, ...any) {})
	c := &clock{t: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}
	s.now = c.now
	return s, c
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (s *Service) idle() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.busy }

func TestDisabledDoesNothing(t *testing.T) {
	t.Parallel()
	llm := newFakeLLM(t)
	s := NewService(ParseConfig("", llm.URL, "", "", "", ""), NewLLMClient(llm.URL, "test-model", "", time.Second), fakeTwitch{}, nil, nil)
	if s != nil {
		t.Fatal("disabled config built a service")
	}
	body, err := json.Marshal(s.Get(alice))
	if err != nil || string(body) != "{}" {
		t.Errorf("body = %s, %v; want {}", body, err)
	}
	if n := llm.calls.Load(); n != 0 {
		t.Errorf("%d model calls while disabled", n)
	}
}

func TestGetNeverWaitsAndServesStaleWhileRefreshing(t *testing.T) {
	t.Parallel()
	llm := newFakeLLM(t)
	gate := make(chan struct{})
	llm.set("\"First **line**\"", http.StatusOK, gate)
	s, clk := newTestService(t, llm, fakeTwitch{live: true}, nil)

	// The model is blocked, so a Get that waited for it would hang here.
	for range 5 {
		if got := s.Get(alice); got != (Result{Pending: true}) {
			t.Fatalf("warming up = %+v", got)
		}
	}
	waitFor(t, "the model call", func() bool { return llm.calls.Load() == 1 })
	close(gate)
	waitFor(t, "the first line", s.idle)
	if got := s.Get(alice); got != (Result{Greeting: "First line"}) {
		t.Fatalf("ready = %+v", got)
	}

	gate = make(chan struct{})
	llm.set("Second line", http.StatusOK, gate)
	clk.advance(19 * time.Minute)
	s.Get(alice)
	if !s.idle() {
		t.Fatal("refreshed inside the TTL")
	}
	clk.advance(time.Minute)
	if got := s.Get(alice); got != (Result{Greeting: "First line"}) {
		t.Fatalf("stale = %+v", got)
	}
	waitFor(t, "the refresh call", func() bool { return llm.calls.Load() == 2 })
	if got := s.Get(alice); got.Greeting != "First line" {
		t.Fatalf("during refresh = %+v", got)
	}
	close(gate)
	waitFor(t, "the refresh", s.idle)
	if got := s.Get(alice); got.Greeting != "Second line" {
		t.Fatalf("refreshed = %+v", got)
	}

	// Far past the TTL the old line is dropped rather than shown.
	llm.set("Third line", http.StatusOK, nil)
	clk.advance(staleTTLs * 20 * time.Minute)
	if got := s.Get(alice); got != (Result{Pending: true}) {
		t.Fatalf("very old = %+v", got)
	}
	waitFor(t, "the last refresh", s.idle)
}

func TestOneGenerationAtATime(t *testing.T) {
	t.Parallel()
	llm := newFakeLLM(t)
	gate := make(chan struct{})
	llm.set("Hello there", http.StatusOK, gate)
	s, _ := newTestService(t, llm, fakeTwitch{}, nil)

	get := func(i int) Result { return s.Get(Channel{TwitchID: fmt.Sprint(i), Name: "x"}) }
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() { get(i % 10) })
	}
	wg.Wait()
	waitFor(t, "the model call", func() bool { return llm.calls.Load() == 1 })
	close(gate)
	// Channels that were turned away get their turn on later requests.
	waitFor(t, "every channel", func() bool {
		ready := 0
		for i := range 10 {
			if get(i).Greeting != "" {
				ready++
			}
		}
		return ready == 10
	})
	if calls, peak := llm.calls.Load(), llm.maxInFlight.Load(); calls != 10 || peak != 1 {
		t.Errorf("calls = %d (want 10), peak concurrency = %d (want 1)", calls, peak)
	}
}

func TestTimeoutIsEmptyThenBacksOff(t *testing.T) {
	t.Parallel()
	llm := newFakeLLM(t)
	llm.set("too late", http.StatusOK, make(chan struct{})) // never opens
	s, clk := newTestService(t, llm, fakeTwitch{}, nil)
	s.cfg.Timeout = 30 * time.Millisecond

	s.Get(alice)
	waitFor(t, "the timeout", s.idle)
	for range 3 {
		if got := s.Get(alice); got != (Result{}) {
			t.Fatalf("after timeout = %+v, want empty and not pending", got)
		}
	}
	if n := llm.calls.Load(); n != 1 {
		t.Fatalf("%d calls during the backoff, want 1", n)
	}
	llm.set("Recovered", http.StatusOK, nil)
	s.mu.Lock()
	s.cfg.Timeout = 5 * time.Second
	s.mu.Unlock()
	clk.advance(failureBackoff)
	s.Get(alice)
	waitFor(t, "recovery", s.idle)
	if got := s.Get(alice); got.Greeting != "Recovered" {
		t.Errorf("after backoff = %+v", got)
	}
}

func TestFailedRefreshKeepsOldLine(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*fakeLLM){
		"server error":  func(f *fakeLLM) { f.set("x", http.StatusInternalServerError, nil) },
		"empty reply":   func(f *fakeLLM) { f.set("\" \"", http.StatusOK, nil) },
		"server is off": func(f *fakeLLM) { f.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			llm := newFakeLLM(t)
			s, clk := newTestService(t, llm, fakeTwitch{}, nil)
			s.Get(alice)
			waitFor(t, "the first line", s.idle)
			fail(llm)
			clk.advance(20 * time.Minute)
			s.Get(alice)
			waitFor(t, "the failed refresh", s.idle)
			if got := s.Get(alice); got != (Result{Greeting: "Welcome back!"}) {
				t.Errorf("got %+v", got)
			}
			if !s.idle() {
				t.Error("retried inside the backoff")
			}
		})
	}
}

type panickyLLM struct{}

func (panickyLLM) Complete(context.Context, string, string) (string, error) { panic("boom") }

func TestPanicFreesTheSlot(t *testing.T) {
	t.Parallel()
	s := NewService(Config{Enabled: true, Timeout: time.Second, TTL: time.Hour}, panickyLLM{}, fakeTwitch{}, nil, func(string, ...any) {})
	s.Get(alice)
	waitFor(t, "the panic to be recovered", s.idle)
	if got := s.Get(alice); got != (Result{}) {
		t.Errorf("got %+v", got)
	}
}

func TestCacheIsBounded(t *testing.T) {
	t.Parallel()
	s, clk := newTestService(t, newFakeLLM(t), nil, nil)
	for i := range maxEntries + 5 {
		s.finish(Channel{TwitchID: fmt.Sprint(i)}, "hi", nil)
		clk.advance(time.Millisecond)
	}
	if len(s.entries) != maxEntries || s.entries["4"] != nil || s.entries["5"] == nil {
		t.Errorf("%d entries; the oldest should go first", len(s.entries))
	}
}

func TestPromptSources(t *testing.T) {
	t.Parallel()
	down := errors.New("down")
	for _, tc := range []struct {
		name      string
		twitch    fakeTwitch
		chat      *fakeChat
		want, not []string
		chatCalls int32
	}{
		{"live with chat", fakeTwitch{live: true}, &fakeChat{lines: []string{"nice fort", "flood it"}},
			[]string{"Streamer: Alice", "Status: live", "Stream title: Building a fort", "Category: Dwarf Fortress", "Recent chat:\n- nice fort\n- flood it"}, nil, 1},
		{"live, quiet chat", fakeTwitch{live: true}, &fakeChat{},
			[]string{"Status: live", "Building a fort"}, []string{"Recent chat"}, 1},
		{"offline ignores chat", fakeTwitch{}, &fakeChat{lines: []string{"leftover"}},
			[]string{"Status: offline", "Building a fort", "Dwarf Fortress"}, []string{"Recent chat", "leftover"}, 0},
		{"bot unreachable", fakeTwitch{live: true}, &fakeChat{err: down},
			[]string{"Status: live", "Building a fort"}, []string{"Recent chat"}, 1},
		{"twitch unreachable", fakeTwitch{err: down}, &fakeChat{lines: []string{"nice fort"}},
			[]string{"- nice fort"}, []string{"Status", "Stream title"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			llm := newFakeLLM(t)
			s, _ := newTestService(t, llm, tc.twitch, tc.chat)
			s.Get(alice)
			waitFor(t, "the refresh", s.idle)
			if len(llm.prompts) != 1 {
				t.Fatalf("%d prompts", len(llm.prompts))
			}
			for _, want := range tc.want {
				if !strings.Contains(llm.prompts[0], want) {
					t.Errorf("prompt is missing %q:\n%s", want, llm.prompts[0])
				}
			}
			for _, not := range tc.not {
				if strings.Contains(llm.prompts[0], not) {
					t.Errorf("prompt should not have %q:\n%s", not, llm.prompts[0])
				}
			}
			if n := tc.chat.calls.Load(); n != tc.chatCalls {
				t.Errorf("chat read %d times, want %d", n, tc.chatCalls)
			}
		})
	}
}

func TestNothingKnownSkipsTheModel(t *testing.T) {
	t.Parallel()
	llm := newFakeLLM(t)
	s, _ := newTestService(t, llm, fakeTwitch{err: errors.New("down")}, &fakeChat{})
	s.Get(alice)
	waitFor(t, "the refresh", s.idle)
	if got := s.Get(alice); got != (Result{}) || llm.calls.Load() != 0 {
		t.Errorf("got %+v after %d calls", got, llm.calls.Load())
	}
}

func TestPromptIsBoundedAndClean(t *testing.T) {
	t.Parallel()
	chat := make([]string, 20)
	for i := range chat {
		chat[i] = fmt.Sprintf("n%02d ", i) + strings.Repeat("日本", 100)
	}
	p := userPrompt(Context{Name: "A\nB", Title: strings.Repeat("t", 500), Game: "🎮 Chess https://x.example", Chat: chat})
	if len(p) > 900 {
		t.Errorf("prompt is %d bytes", len(p))
	}
	if !strings.Contains(p, "n19 ") || strings.Contains(p, "n00 ") {
		t.Error("the newest chat should win")
	}
	if strings.Index(p, "n18 ") > strings.Index(p, "n19 ") {
		t.Error("chat should be oldest first")
	}
	if !strings.Contains(p, "Streamer: A B\n") || !strings.Contains(p, "Category: Chess\n") {
		t.Errorf("not cleaned:\n%s", p)
	}
}
