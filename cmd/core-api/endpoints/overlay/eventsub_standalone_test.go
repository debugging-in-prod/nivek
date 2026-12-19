package overlay

// Channel points -> coins for broadcasters without an overlay device, driven
// through the real webhook handler and the real slots credit rules
// (slots.NewChannelPointsServiceWithStore over an in-memory store that
// enforces the ledger's (channel, redemption id) uniqueness like the partial
// unique index channel_currency_ledger_redemption_uniq).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
)

const (
	testChannel = "443367221" // broadcaster in redemptionBody
	testChatter = "99"        // user_id in redemptionBody
	testReward  = "reward-coins"
)

// memCoins is an in-memory slots.Store. InTx holds one lock for the whole
// transaction and rolls back by restoring a snapshot, so concurrent
// deliveries behave like serialised Postgres transactions.
type memCoins struct {
	mu       sync.Mutex
	cp       map[string]slots.ChannelPointsSettings
	balances map[string]int64
	ledger   []slots.LedgerEntry
	loadErr  error
}

func newMemCoins() *memCoins {
	return &memCoins{cp: map[string]slots.ChannelPointsSettings{}, balances: map[string]int64{}}
}

func (m *memCoins) LoadSettings(context.Context, string) (slots.Settings, bool, error) {
	return slots.Settings{}, false, nil
}

func (m *memCoins) LoadChannelPointsSettings(_ context.Context, ch string) (slots.ChannelPointsSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return slots.ChannelPointsSettings{}, false, m.loadErr
	}
	s, ok := m.cp[ch]
	return s, ok, nil
}

func (m *memCoins) ChannelPointsRewards(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for ch, s := range m.cp {
		out[ch] = s.RewardID
	}
	return out, nil
}

func (m *memCoins) TopBalances(context.Context, string, int) ([]slots.LeaderboardEntry, error) {
	return nil, nil
}

func (m *memCoins) InTx(_ context.Context, fn func(tx slots.Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	balances := make(map[string]int64, len(m.balances))
	for k, v := range m.balances {
		balances[k] = v
	}
	ledgerLen := len(m.ledger)
	if err := fn(memTx{m}); err != nil {
		m.balances, m.ledger = balances, m.ledger[:ledgerLen]
		return err
	}
	return nil
}

func balKey(ch, chatter string) string { return ch + "|" + chatter }

func (m *memCoins) balance(ch, chatter string) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.balances[balKey(ch, chatter)]
	return b, ok
}

func (m *memCoins) redemptionRows(ch, redemptionID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.ledger {
		if e.ChannelTwitchID == ch && e.RedemptionID != nil && *e.RedemptionID == redemptionID {
			n++
		}
	}
	return n
}

func (m *memCoins) ledgerLen() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.ledger)
}

// memTx runs with memCoins.mu held by InTx.
type memTx struct{ m *memCoins }

func (t memTx) EnsureBalance(ch, chatter, _ string, start int64) (bool, error) {
	if _, ok := t.m.balances[balKey(ch, chatter)]; ok {
		return false, nil
	}
	t.m.balances[balKey(ch, chatter)] = start
	return true, nil
}

func (t memTx) LockBalance(ch, chatter string) (int64, error) {
	b, ok := t.m.balances[balKey(ch, chatter)]
	if !ok {
		return 0, errors.New("no balance row")
	}
	return b, nil
}

func (t memTx) SetBalance(ch, chatter, _ string, balance int64) error {
	t.m.balances[balKey(ch, chatter)] = balance
	return nil
}

func (t memTx) AppendLedger(e slots.LedgerEntry) error {
	t.m.ledger = append(t.m.ledger, e)
	return nil
}

func (t memTx) AppendRedemptionLedger(e slots.LedgerEntry) (bool, error) {
	if e.RedemptionID == nil || *e.RedemptionID == "" {
		return false, errors.New("empty redemption id")
	}
	for _, old := range t.m.ledger {
		if old.RedemptionID != nil && old.ChannelTwitchID == e.ChannelTwitchID && *old.RedemptionID == *e.RedemptionID {
			return false, nil
		}
	}
	t.m.ledger = append(t.m.ledger, e)
	return true, nil
}

// redemptionBodyWith is redemptionBody with a chosen reward id and status.
func redemptionBodyWith(redemptionID, rewardID, status string, cost int) string {
	return fmt.Sprintf(`{
		"subscription": {"type":"channel.channel_points_custom_reward_redemption.add",
		                 "condition":{"broadcaster_user_id":%q}},
		"event": {"id":%q,"user_id":%q,"user_login":"viewer","user_name":"Viewer",
		          "user_input":"","status":%q,
		          "reward":{"id":%q,"title":"Buy coins","cost":%d}}
	}`, testChannel, redemptionID, testChatter, status, rewardID, cost)
}

// (a) A broadcaster with channel points configured and NO overlay device:
// the redemption is credited floor(cost / rate) coins and never touches the
// overlay relay (no ingest, no push).
func TestStandaloneRedemptionCreditsWithoutDevice(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	credits := slots.NewChannelPointsServiceWithStore(store)
	relay := &fakeIngester{isNew: true, hasDevice: false}
	pusher := &fakePusher{}

	code := serveEventSub(t, relay, pusher, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 250)))
	if code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	if len(relay.ingests) != 0 || pusher.pushes != 0 {
		t.Fatalf("no-device redemption reached the overlay relay: ingests=%d pushes=%d", len(relay.ingests), pusher.pushes)
	}
	if relay.deviceCalls != 1 {
		t.Fatalf("device lookups = %d, want 1", relay.deviceCalls)
	}
	// Default start balance 100 + floor(250/100) = 2.
	if b, ok := store.balance(testChannel, testChatter); !ok || b != slots.DefaultSettings().StartBalance+2 {
		t.Fatalf("balance = %d (row %v), want start+2", b, ok)
	}
	if n := store.redemptionRows(testChannel, "red-1"); n != 1 {
		t.Fatalf("redemption ledger rows = %d, want 1", n)
	}
}

// A transient credit failure without a device still asks Twitch to retry
// (500), and the retry credits once.
func TestStandaloneRedemptionTransientFailureRetries(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	store.loadErr = errors.New("db down")
	credits := slots.NewChannelPointsServiceWithStore(store)
	relay := &fakeIngester{isNew: true}

	if code := serveEventSub(t, relay, &fakePusher{}, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100))); code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", code)
	}
	store.mu.Lock()
	store.loadErr = nil
	store.mu.Unlock()
	if code := serveEventSub(t, relay, &fakePusher{}, credits, signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100))); code != http.StatusNoContent {
		t.Fatalf("retry status = %d", code)
	}
	if n := store.redemptionRows(testChannel, "red-1"); n != 1 || len(relay.ingests) != 0 {
		t.Fatalf("rows = %d ingests = %d", n, len(relay.ingests))
	}
}

// A failed device lookup fails open: the redemption is ingested for the
// overlay as before, and still credited.
func TestStandaloneRedemptionDeviceLookupFailsOpen(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	relay := &fakeIngester{isNew: true, deviceErr: errors.New("db down")}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, slots.NewChannelPointsServiceWithStore(store), signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBody("red-1", 100)))
	if code != http.StatusNoContent || len(relay.ingests) != 1 || pusher.pushes != 1 {
		t.Fatalf("status=%d ingests=%d pushes=%d", code, len(relay.ingests), pusher.pushes)
	}
	if n := store.redemptionRows(testChannel, "red-1"); n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

// (b) The same redemption delivered along both paths -- once while the
// broadcaster has an overlay device (ingested + credited) and again under a
// different Twitch message id without one (credit only), plus a replay of
// each -- is credited exactly once: the key is (channel, redemption id), not
// the message id or the path.
func TestRedemptionDeliveredBothPathsCreditsOnce(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	credits := slots.NewChannelPointsServiceWithStore(store)
	start := slots.DefaultSettings().StartBalance

	withDevice := &fakeIngester{isNew: true, hasDevice: true}
	withDevicePusher := &fakePusher{}
	if code := serveEventSub(t, withDevice, withDevicePusher, credits, signedRequest("msg-overlay", overlayrelay.SubTypeRedemption, redemptionBody("red-dup", 300))); code != http.StatusNoContent {
		t.Fatalf("overlay path status = %d", code)
	}
	if len(withDevice.ingests) != 1 || withDevicePusher.pushes != 1 {
		t.Fatalf("overlay path: ingests=%d pushes=%d", len(withDevice.ingests), withDevicePusher.pushes)
	}

	standalone := &fakeIngester{isNew: true, hasDevice: false}
	for _, msgID := range []string{"msg-standalone", "msg-standalone", "msg-overlay"} {
		if code := serveEventSub(t, standalone, &fakePusher{}, credits, signedRequest(msgID, overlayrelay.SubTypeRedemption, redemptionBody("red-dup", 300))); code != http.StatusNoContent {
			t.Fatalf("standalone %s status = %d", msgID, code)
		}
	}
	if b, _ := store.balance(testChannel, testChatter); b != start+3 {
		t.Fatalf("balance = %d, want %d (credited once)", b, start+3)
	}
	// The ledger also holds the lazy start-balance grant; only one row is
	// the redemption credit.
	if n := store.redemptionRows(testChannel, "red-dup"); n != 1 {
		t.Fatalf("redemption rows = %d, want 1", n)
	}
}

// (b, concurrent) Both paths racing: many concurrent deliveries of one
// redemption, half with a device and half without, credit it once.
func TestRedemptionConcurrentDeliveriesCreditOnce(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	credits := slots.NewChannelPointsServiceWithStore(store)
	h := func(hasDevice bool, msgID string) int {
		return serveEventSub(t, &fakeIngester{isNew: true, hasDevice: hasDevice}, &fakePusher{}, credits,
			signedRequest(msgID, overlayrelay.SubTypeRedemption, redemptionBody("red-race", 500)))
	}

	var wg sync.WaitGroup
	codes := make(chan int, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes <- h(i%2 == 0, fmt.Sprintf("msg-%d", i%3))
		}(i)
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusNoContent {
			t.Fatalf("status = %d", code)
		}
	}
	if b, _ := store.balance(testChannel, testChatter); b != slots.DefaultSettings().StartBalance+5 {
		t.Fatalf("balance = %d, want start+5", b)
	}
	if n := store.redemptionRows(testChannel, "red-race"); n != 1 {
		t.Fatalf("redemption rows = %d, want 1", n)
	}
}

// (c) Without a device, nothing is credited for a mismatched reward, a channel
// that has not opted in (no row, blank or malformed reward id), or a status
// other than unfulfilled/fulfilled; every case is acknowledged (204) and
// touches neither the overlay relay nor the store.
func TestStandaloneRedemptionCreditsNothing(t *testing.T) {
	cases := []struct {
		name   string
		cp     *slots.ChannelPointsSettings // nil = no settings row
		body   string
		status string
	}{
		{"other reward", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}, redemptionBodyWith("r1", "some-other-reward", "unfulfilled", 500), ""},
		{"reward differs by case", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}, redemptionBodyWith("r1", "REWARD-COINS", "unfulfilled", 500), ""},
		{"no settings row", nil, redemptionBodyWith("r1", testReward, "unfulfilled", 500), ""},
		{"channel points off (blank id)", &slots.ChannelPointsSettings{RewardID: "  ", PointsPerCoin: 100}, redemptionBodyWith("r1", testReward, "unfulfilled", 500), ""},
		{"malformed stored id", &slots.ChannelPointsSettings{RewardID: "reward coins", PointsPerCoin: 100}, redemptionBodyWith("r1", "reward coins", "unfulfilled", 500), ""},
		{"canceled", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}, redemptionBodyWith("r1", testReward, "canceled", 500), ""},
		{"unknown status", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}, redemptionBodyWith("r1", testReward, "pending", 500), ""},
		{"empty status", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}, redemptionBodyWith("r1", testReward, "", 500), ""},
		{"below rate", &slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 1000}, redemptionBodyWith("r1", testReward, "unfulfilled", 999), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newMemCoins()
			if c.cp != nil {
				store.cp[testChannel] = *c.cp
			}
			relay := &fakeIngester{isNew: true, hasDevice: false}
			pusher := &fakePusher{}
			code := serveEventSub(t, relay, pusher, slots.NewChannelPointsServiceWithStore(store), signedRequest("msg-1", overlayrelay.SubTypeRedemption, c.body))
			if code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			if _, ok := store.balance(testChannel, testChatter); ok || store.ledgerLen() != 0 {
				t.Fatalf("credited something: ledger=%d", store.ledgerLen())
			}
			if len(relay.ingests) != 0 || pusher.pushes != 0 {
				t.Fatalf("reached the overlay relay: ingests=%d pushes=%d", len(relay.ingests), pusher.pushes)
			}
		})
	}
}

// A fulfilled redemption (auto-fulfilled reward) counts like unfulfilled.
func TestStandaloneRedemptionFulfilledCredits(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	code := serveEventSub(t, &fakeIngester{}, &fakePusher{}, slots.NewChannelPointsServiceWithStore(store),
		signedRequest("msg-1", overlayrelay.SubTypeRedemption, redemptionBodyWith("r-f", testReward, "fulfilled", 100)))
	if code != http.StatusNoContent || store.redemptionRows(testChannel, "r-f") != 1 {
		t.Fatalf("status = %d rows = %d", code, store.redemptionRows(testChannel, "r-f"))
	}
}

// Cheers and power-ups are never gated on the device check or credited: they
// only arrive for broadcasters with a device, and ingest exactly as before.
func TestNonRedemptionIgnoresStandalonePath(t *testing.T) {
	store := newMemCoins()
	store.cp[testChannel] = slots.ChannelPointsSettings{RewardID: testReward, PointsPerCoin: 100}
	relay := &fakeIngester{isNew: true, hasDevice: false}
	pusher := &fakePusher{}
	code := serveEventSub(t, relay, pusher, slots.NewChannelPointsServiceWithStore(store), signedRequest("msg-c", overlayrelay.SubTypeCheer, cheerBody))
	if code != http.StatusNoContent || len(relay.ingests) != 1 || store.ledgerLen() != 0 {
		t.Fatalf("status=%d ingests=%d ledger=%d", code, len(relay.ingests), store.ledgerLen())
	}
}
