// CoreApiClient is the Bot's path to talk with the API
// Communication setup here is Bot --> CoreAPI

package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/activity"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/bitsgoals"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/commands"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/hangman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/overlayrelay"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/promo"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/quote"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/slots"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/stats"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/user"
)

// CoreAPIClient is the bot's only path to persistent state. Every call signs
// the request body + method + path + timestamp with HMAC-SHA256 and includes:
//
//	X-Nivek-Timestamp: unix seconds
//	X-Nivek-HMAC:      hex(SHA256(key, <METHOD>\n<PATH>\n<QUERY>\n<TS>\n<BODY>))
//
// Matches the canonical-string format enforced by
// nivekmiddleware.NewHMACMiddleware on core-api.

type CoreAPIClient interface {
	CreateNewUser(newUser *user.User) error
	HealLegacyUser(user *user.User) error
	PushState(broadcasterUserLogin *string, isLive bool) error
	OptOutUser(login string) error
	IsChannelOptedIn(login string) (bool, error)
	GetActiveChannels() ([]user.User, error)

	GetGlobalEnabledCommands() ([]commands.Commands, error)
	// GetChannelCommands returns a channel's enabled custom commands, loaded on
	// go-live.
	GetChannelCommands(channelTwitchID string) ([]commands.Commands, error)
	// IncrementCommandUse bumps a channel custom command's use counter and
	// returns the new value (backs the ${count} response variable).
	IncrementCommandUse(ctx context.Context, commandID int, channelTwitchID string) (int, error)
	// ManageChannelCommand applies a chat "!cmd add|edit|del" to a channel's
	// custom commands. A refused request comes back with OK=false, not an error.
	ManageChannelCommand(req commands.ChatManageRequest) (commands.ChatManageResult, error)

	// GetChannelActivities returns the channel's activity On/Off switches.
	GetChannelActivities(ctx context.Context, channelTwitchID string) (activity.States, error)

	CreatePromo(channel, broadcasterId, message string, intervalSeconds int) error
	GetActivePromos() ([]promo.Promo, error)
	EditLastPromo(channel, message string, intervalSeconds int) (bool, error)
	DeleteLastPromo(channel string) (bool, error)

	GetStalkTarget(channel string) (target, lastMessage string, found bool, err error)
	SetStalkTarget(channel, target, setBy string) error
	ClearStalkTarget(channel string) (found bool, err error)
	SetStalkLastMessage(channel, target, message string) error

	// GetQuote returns the channel's quote #number, or a random one when
	// number <= 0. found is false when there is no such quote.
	GetQuote(channelTwitchID string, number int) (q quote.Quote, found bool, err error)
	// AddQuote stores a quote and returns it with its per-channel number.
	AddQuote(channelTwitchID, text, addedBy string) (quote.Quote, error)
	// DeleteQuote removes quote #number. found is false when it didn't exist.
	DeleteQuote(channelTwitchID string, number int) (found bool, err error)

	IncrementBread(channel, chatter string) (int, error)
	GetBreadTotal(channel string) (int, error)

	GetAutoShoutChattersForChannel(broadcasterId *string) ([]string, error)
	IncrementAutoShoutCount(broadcasterId int, chattername string) error

	LurkOnMessage(channel, chatter string) int

	GoFishing(channel, chatter string) (string, error)

	DadRandom(channel string) (string, error)
	DadAdd(channel, response string) error
	DadRemove(channel string, id int) error
	GetDadUsage(broadcasterId int) (map[string]int, error)
	IncrementDadRoll(broadcaster int, chattername string) error
	PushHangmanGameState(game *hangman.Game, channel string) error

	// RecordCommandUsage ships a batch of per-channel command-usage counters
	// (issue #177). Analytics only: callers log and drop on error.
	RecordCommandUsage(ctx context.Context, counts []stats.UsageCount) error

	// SlotsSpin runs one !slots spin server-side (outcome, ledger and overlay
	// event all happen in core-api) and returns the result.
	SlotsSpin(ctx context.Context, req slots.SpinRequest) (slots.SpinResponse, error)
	// CurrencyBalance returns a chatter's balance in one channel, creating it
	// with the starting grant on first use.
	CurrencyBalance(ctx context.Context, req slots.BalanceRequest) (slots.BalanceResponse, error)
	// SlotsRefill runs one !refill server-side: credits the refill amount only
	// when the chatter's balance in the channel is 0.
	SlotsRefill(ctx context.Context, req slots.RefillRequest) (slots.RefillResponse, error)
	// CurrencyTop returns the channel's top balances for !top. Read-only.
	CurrencyTop(ctx context.Context, channelTwitchID string) (slots.LeaderboardResponse, error)
	// RouletteSpin runs one !roulette spin server-side (outcome, ledger and
	// overlay event all happen in core-api) and returns the result.
	RouletteSpin(ctx context.Context, req slots.RouletteSpinRequest) (slots.RouletteSpinResponse, error)

	// GoalStatus returns the channel's group Bits goal for !goal: the active
	// goal with its top contributors, else a recently unlocked goal, else none.
	// Read-only.
	GoalStatus(ctx context.Context, channelTwitchID string) (bitsgoals.StatusResponse, error)
	// GoalCreate starts an active goal. A channel that already has one comes
	// back as Status "exists" with that goal, not as an error.
	GoalCreate(ctx context.Context, req bitsgoals.CreateRequest) (bitsgoals.CreateResponse, error)
	// GoalCancel cancels the channel's active goal; Status "none" when there
	// is none. Unlocked goals are never touched.
	GoalCancel(ctx context.Context, channelTwitchID string) (bitsgoals.CancelResponse, error)
	// GoalAdd counts the broadcaster's manual test add (!goal add <bits>)
	// toward the active goal. No active goal is Status "none" and a
	// redelivered message is "duplicate", not errors.
	GoalAdd(ctx context.Context, req bitsgoals.AddRequest) (bitsgoals.AddResponse, error)

	// PushOverlayCommand sends one evaluated chat command to the channel's
	// connected overlay. Live only: with no overlay connected it is dropped and
	// comes back as Delivered false, not an error.
	PushOverlayCommand(ctx context.Context, req overlayrelay.CommandRequest) (overlayrelay.CommandResponse, error)
	// PushOverlayActivity sends a channel's current chat activity level to its
	// connected overlay. Live only, like PushOverlayCommand.
	PushOverlayActivity(ctx context.Context, req overlayrelay.ActivityRequest) (overlayrelay.ActivityResponse, error)
}

type coreAPIClientImpl struct {
	baseURL    string
	hmacKey    []byte
	httpClient *http.Client
}

func NewCoreAPIClient(baseURL, hmacKeyHex string) (CoreAPIClient, error) {
	if baseURL == "" {
		return nil, fmt.Errorf("CORE_API_URL is empty")
	}
	key, err := hex.DecodeString(hmacKeyHex)
	if err != nil {
		return nil, fmt.Errorf("BOT_API_HMAC_KEY is not valid hex: %w", err)
	}
	if len(key) < 16 {
		// Server enforces 32-byte minimum via deploy convention; 16 here is a
		// sanity floor that catches obvious typos like a 2-char key.
		return nil, fmt.Errorf("BOT_API_HMAC_KEY too short (%d bytes)", len(key))
	}
	return &coreAPIClientImpl{
		baseURL:    strings.TrimRight(baseURL, "/"),
		hmacKey:    key,
		httpClient: &http.Client{Timeout: 10 * time.Second, Transport: ipv4OnlyTransport()},
	}, nil
}

func (c *coreAPIClientImpl) CreateNewUser(newUser *user.User) error {
	body, err := json.Marshal(newUser)
	if err != nil {
		return fmt.Errorf("failed to marshal CreateNewUser request body for broadcaster %s - %w", *newUser.TwitchLogin, err)
	}

	if err := c.do(http.MethodPut, PutCreateNewUser, "", body, nil); err != nil {
		return fmt.Errorf("CreateNewUser request failed for broadcaster %d - %w", newUser.TwitchLogin, err)
	}

	return nil
}

func (c *coreAPIClientImpl) HealLegacyUser(user *user.User) error {
	body, err := json.Marshal(user)
	if err != nil {
		return fmt.Errorf("failed to marshal HealLegacyUser user object: %+v - %w", user, err)
	}

	if err := c.do(http.MethodPost, PostHealLegacyUser, "", body, nil); err != nil {
		return fmt.Errorf("heal legacy user request failed for user: %+v - %w", user, err)
	}

	return nil
}

func (c *coreAPIClientImpl) PushState(broadcasterUserLogin *string, isLive bool) error {
	var request struct {
		BroadcasterUserLogin *string `json:"twitch_login"`
		IsLive               bool    `json:"is_live"`
	}

	request.BroadcasterUserLogin = broadcasterUserLogin
	request.IsLive = isLive

	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("failed to marshal PushState request body for broadcaster %s state %v - %w",
			*broadcasterUserLogin,
			isLive,
			err,
		)
	}

	if err := c.do(http.MethodPut, PutBroadcasterState, "", body, nil); err != nil {
		return err
	}

	return nil
}

// OptOutUser sets bot_opt_in=false for the given channel login, so the bot no
// longer rejoins them at boot (GetActiveChannels filters on bot_opt_in). Used by
// the !banish command. The user row and its data are preserved.
func (c *coreAPIClientImpl) OptOutUser(login string) error {
	var request struct {
		BroadcasterUserLogin string `json:"twitch_login"`
	}
	request.BroadcasterUserLogin = login

	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("failed to marshal OptOutUser request body for %s - %w", login, err)
	}

	if err := c.do(http.MethodPost, PostBotOptOut, "", body, nil); err != nil {
		return err
	}

	return nil
}

// IsChannelOptedIn reports whether the given channel login currently has
// bot_opt_in=true. Used by the go-live handler to decide whether to (re)join a
// channel that isn't in the in-memory tracking list — distinguishing a brand-new
// opted-in user from a banished/opted-out channel.
func (c *coreAPIClientImpl) IsChannelOptedIn(login string) (bool, error) {
	var request struct {
		TwitchLogin string `json:"twitch_login"`
	}
	request.TwitchLogin = login

	body, err := json.Marshal(request)
	if err != nil {
		return false, fmt.Errorf("failed to marshal IsChannelOptedIn request body for %s - %w", login, err)
	}

	var resp struct {
		OptedIn bool `json:"opted_in"`
	}
	if err := c.do(http.MethodPost, PostBotOptInCheck, "", body, &resp); err != nil {
		return false, err
	}

	return resp.OptedIn, nil
}

func (c *coreAPIClientImpl) GetActiveChannels() ([]user.User, error) {
	var resp struct {
		Channels []user.User `json:"channels"`
	}
	if err := c.do(http.MethodGet, GetActiveChannels, "", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Channels, nil
}

func (c *coreAPIClientImpl) GetGlobalEnabledCommands() ([]commands.Commands, error) {
	var resp struct {
		Commands []commands.Commands `json:"commands"`
	}
	if err := c.do(http.MethodGet, GetGlobalEnabledCommands, "", nil, &resp); err != nil {
		return nil, err
	}

	return resp.Commands, nil
}

// GetChannelCommands returns the enabled channel-scoped custom commands for one
// broadcaster (by Twitch id). The bot fetches these on stream.online — and at
// boot for channels already live — so a channel's custom triggers respond only
// while it's broadcasting.
func (c *coreAPIClientImpl) GetChannelCommands(channelTwitchID string) ([]commands.Commands, error) {
	var resp struct {
		Commands []commands.Commands `json:"commands"`
	}
	if err := c.do(
		http.MethodGet,
		strings.Replace(GetBotChannelCommands, ":bid", url.PathEscape(channelTwitchID), 1),
		"",
		nil,
		&resp,
	); err != nil {
		return nil, err
	}
	return resp.Commands, nil
}

// IncrementCommandUse bumps the use counter of one channel custom command
// (scoped to channelTwitchID so the bot can only touch that channel's row) and
// returns the new count.
func (c *coreAPIClientImpl) IncrementCommandUse(ctx context.Context, commandID int, channelTwitchID string) (int, error) {
	body, _ := json.Marshal(map[string]any{
		"command_id":        commandID,
		"channel_twitch_id": channelTwitchID,
	})
	var resp struct {
		Count int `json:"count"`
	}
	if err := c.doCtx(ctx, http.MethodPost, PostBotCommandUse, "", body, &resp); err != nil {
		return 0, err
	}
	return resp.Count, nil
}

func (c *coreAPIClientImpl) GetChannelActivities(ctx context.Context, channelTwitchID string) (activity.States, error) {
	var resp activity.StatesResponse
	path := strings.Replace(GetBotActivities, ":bid", url.PathEscape(channelTwitchID), 1)
	if err := c.doCtx(ctx, http.MethodGet, path, "", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Activities, nil
}

// CreatePromo saves a new recurring message for the channel. Used by the
// !newpromo chat command; the dashboard writes through its own authed endpoint.
func (c *coreAPIClientImpl) CreatePromo(channel, broadcasterId, message string, intervalSeconds int) error {
	body, _ := json.Marshal(map[string]any{
		"channel":          channel,
		"broadcaster_id":   broadcasterId,
		"message":          message,
		"interval_seconds": intervalSeconds,
	})
	return c.do(http.MethodPost, PostBotPromoCreate, "", body, nil)
}

// GetActivePromos returns every enabled promo across all channels — the full
// set the bot's scheduler evaluates each tick.
func (c *coreAPIClientImpl) GetActivePromos() ([]promo.Promo, error) {
	var resp struct {
		Promos []promo.Promo `json:"promos"`
	}
	if err := c.do(http.MethodGet, GetBotPromos, "", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Promos, nil
}

// EditLastPromo replaces the message + interval of the channel's most recently
// touched promo. found is false when the channel has no promos to edit.
func (c *coreAPIClientImpl) EditLastPromo(channel, message string, intervalSeconds int) (bool, error) {
	body, _ := json.Marshal(map[string]any{
		"channel":          channel,
		"message":          message,
		"interval_seconds": intervalSeconds,
	})
	var resp struct {
		Found bool `json:"found"`
	}
	if err := c.do(http.MethodPost, PostBotPromoEditLast, "", body, &resp); err != nil {
		return false, err
	}
	return resp.Found, nil
}

// DeleteLastPromo deletes the channel's most recently touched promo. found is
// false when the channel has no promos to delete.
func (c *coreAPIClientImpl) DeleteLastPromo(channel string) (bool, error) {
	body, _ := json.Marshal(map[string]any{"channel": channel})
	var resp struct {
		Found bool `json:"found"`
	}
	if err := c.do(http.MethodPost, PostBotPromoDeleteLast, "", body, &resp); err != nil {
		return false, err
	}
	return resp.Found, nil
}

// ManageChannelCommand posts a chat !cmd request to core-api.
func (c *coreAPIClientImpl) ManageChannelCommand(req commands.ChatManageRequest) (commands.ChatManageResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return commands.ChatManageResult{}, fmt.Errorf("marshal manage command request: %w", err)
	}
	var resp commands.ChatManageResult
	if err := c.do(http.MethodPost, PostBotManageChannelCommand, "", body, &resp); err != nil {
		return commands.ChatManageResult{}, err
	}
	return resp, nil
}

// GetStalkTarget returns the chatter this channel is configured to !stalk and
// that chatter's last persisted message. found is false when the channel has
// no target yet.
func (c *coreAPIClientImpl) GetStalkTarget(channel string) (string, string, bool, error) {
	q := url.Values{}
	q.Set("channel", channel)
	var resp struct {
		Found       bool   `json:"found"`
		Target      string `json:"target"`
		LastMessage string `json:"last_message"`
	}
	if err := c.do(http.MethodGet, GetBotStalkTarget, q.Encode(), nil, &resp); err != nil {
		return "", "", false, err
	}
	return resp.Target, resp.LastMessage, resp.Found, nil
}

// SetStalkTarget upserts the channel's !stalk target. Used by `!stalk set`.
func (c *coreAPIClientImpl) SetStalkTarget(channel, target, setBy string) error {
	body, _ := json.Marshal(map[string]string{
		"channel": channel,
		"target":  target,
		"set_by":  setBy,
	})
	return c.do(http.MethodPost, PostBotStalkSet, "", body, nil)
}

// ClearStalkTarget deletes the channel's !stalk target. found is false when
// the channel had no target.
func (c *coreAPIClientImpl) ClearStalkTarget(channel string) (bool, error) {
	body, _ := json.Marshal(map[string]string{"channel": channel})
	var resp struct {
		Found bool `json:"found"`
	}
	if err := c.do(http.MethodPost, PostBotStalkClear, "", body, &resp); err != nil {
		return false, err
	}
	return resp.Found, nil
}

// SetStalkLastMessage persists the target's latest chat line so a bot restart
// can still quote it. Best-effort: the caller logs and moves on if it fails.
func (c *coreAPIClientImpl) SetStalkLastMessage(channel, target, message string) error {
	body, _ := json.Marshal(map[string]string{
		"channel": channel,
		"target":  target,
		"message": message,
	})
	return c.do(http.MethodPost, PostBotStalkLastMessage, "", body, nil)
}

// GetQuote fetches the channel's quote #number (random when number <= 0).
func (c *coreAPIClientImpl) GetQuote(channelTwitchID string, number int) (quote.Quote, bool, error) {
	q := url.Values{}
	q.Set("channel_twitch_id", channelTwitchID)
	if number > 0 {
		q.Set("number", strconv.Itoa(number))
	}
	var resp struct {
		Found bool         `json:"found"`
		Quote *quote.Quote `json:"quote"`
	}
	if err := c.do(http.MethodGet, GetBotQuote, q.Encode(), nil, &resp); err != nil {
		return quote.Quote{}, false, err
	}
	if !resp.Found || resp.Quote == nil {
		return quote.Quote{}, false, nil
	}
	return *resp.Quote, true, nil
}

// AddQuote stores a new quote for the channel. Used by `!quote add`.
func (c *coreAPIClientImpl) AddQuote(channelTwitchID, text, addedBy string) (quote.Quote, error) {
	body, _ := json.Marshal(map[string]string{
		"channel_twitch_id": channelTwitchID,
		"text":              text,
		"added_by":          addedBy,
	})
	var resp struct {
		Quote *quote.Quote `json:"quote"`
	}
	if err := c.do(http.MethodPost, PostBotQuoteAdd, "", body, &resp); err != nil {
		return quote.Quote{}, err
	}
	if resp.Quote == nil {
		return quote.Quote{}, fmt.Errorf("core-api returned no quote")
	}
	return *resp.Quote, nil
}

// DeleteQuote removes the channel's quote #number. Used by `!quote del`.
func (c *coreAPIClientImpl) DeleteQuote(channelTwitchID string, number int) (bool, error) {
	body, _ := json.Marshal(map[string]any{
		"channel_twitch_id": channelTwitchID,
		"number":            number,
	})
	var resp struct {
		Found bool `json:"found"`
	}
	if err := c.do(http.MethodPost, PostBotQuoteDelete, "", body, &resp); err != nil {
		return false, err
	}
	return resp.Found, nil
}

func (c *coreAPIClientImpl) IncrementBread(channel, chatter string) (int, error) {
	body, _ := json.Marshal(map[string]string{"channel": channel, "chatter": chatter})
	var resp struct {
		Count int `json:"count"`
	}
	if err := c.do(http.MethodPost, PostBotBreadIncrement, "", body, &resp); err != nil {
		return 0, err
	}
	return resp.Count, nil
}

func (c *coreAPIClientImpl) GetBreadTotal(channel string) (int, error) {
	q := url.Values{}
	q.Set("channel", channel)
	var resp struct {
		Total int `json:"total"`
	}
	if err := c.do(http.MethodGet, GetBotBreadTotal, q.Encode(), nil, &resp); err != nil {
		return 0, err
	}
	return resp.Total, nil
}

// IncrementAutoShoutCount bumps shout_count for one (broadcaster, chatter) row
// in auto_shout — called by the bot when it fires an auto-shoutout. Best-effort:
// the caller logs and moves on if it fails (the shoutout already went out).
func (c *coreAPIClientImpl) IncrementAutoShoutCount(broadcasterId int, chattername string) error {
	body, _ := json.Marshal(map[string]any{"twitch_id": broadcasterId, "chattername": chattername})
	return c.do(http.MethodPost, PostBotAutoShoutIncrement, "", body, nil)
}

func (c *coreAPIClientImpl) GetAutoShoutChattersForChannel(broadcasterId *string) ([]string, error) {
	var chatters []string
	if err := c.do(
		http.MethodGet,
		strings.Replace(
			GetBotAutoShouters,
			":bid",
			url.PathEscape(*broadcasterId),
			1,
		),
		"",
		nil,
		&chatters,
	); err != nil {
		return []string{}, err
	}

	return chatters, nil
}

func (c *coreAPIClientImpl) LurkOnMessage(channel, chatter string) int {
	body, _ := json.Marshal(map[string]string{"channel": channel, "chatter": chatter})
	var resp struct {
		Count int `json:"count"`
	}
	if err := c.do(http.MethodPost, PostBotLurkMessage, "", body, &resp); err != nil {
		// Mirror lurk.OnMessage's swallow-and-return-0 behavior so the
		// caller's `count > 0` gate keeps working untouched.
		return 0
	}
	return resp.Count
}

func (c *coreAPIClientImpl) GoFishing(channel, chatter string) (string, error) {
	body, _ := json.Marshal(map[string]string{"channel": channel, "chatter": chatter})
	var resp struct {
		Message string `json:"message"`
	}
	if err := c.do(http.MethodPost, PostBotFishGo, "", body, &resp); err != nil {
		return "", err
	}
	return resp.Message, nil
}

// DadRandom returns a random !dad response for the channel (globals + the
// channel's own), incrementing its usage server-side. An empty string means the
// channel has no responses; the caller should stay quiet.
func (c *coreAPIClientImpl) DadRandom(channel string) (string, error) {
	body, _ := json.Marshal(map[string]string{"channel": channel})
	var resp struct {
		Response string `json:"response"`
	}
	if err := c.do(http.MethodPost, PostBotDadRandom, "", body, &resp); err != nil {
		return "", err
	}
	return resp.Response, nil
}

// DadAdd adds a channel-scoped !dad response.
func (c *coreAPIClientImpl) DadAdd(channel, response string) error {
	body, _ := json.Marshal(map[string]string{"channel": channel, "response": response})
	return c.do(http.MethodPost, PostBotDadAdd, "", body, nil)
}

// DadRemove deletes one of the channel's own !dad responses by id.
func (c *coreAPIClientImpl) DadRemove(channel string, id int) error {
	body, _ := json.Marshal(map[string]any{"channel": channel, "id": id})
	return c.do(http.MethodPost, PostBotDadRemove, "", body, nil)
}

// GetDadUsage returns chatter -> rolls-served for the broadcaster's current
// stream, used to rehydrate the in-memory !dad rate-limit counters on boot.
func (c *coreAPIClientImpl) GetDadUsage(broadcasterId int) (map[string]int, error) {
	body, _ := json.Marshal(map[string]any{"twitch_id": broadcasterId})
	var usage map[string]int
	if err := c.do(http.MethodPost, PostBotDadUsage, "", body, &usage); err != nil {
		return nil, err
	}
	return usage, nil
}

// IncrementDadRoll persists one counted !dad roll for a chatter, stamping the
// broadcaster's current stream_key. Best-effort: the caller logs and moves on
// (the in-memory counter is the authority for the running stream).
func (c *coreAPIClientImpl) IncrementDadRoll(broadcasterId int, chattername string) error {
	body, _ := json.Marshal(map[string]any{"twitch_id": broadcasterId, "chattername": chattername})
	return c.do(http.MethodPost, PostBotDadIncrement, "", body, nil)
}

func (c *coreAPIClientImpl) PushHangmanGameState(game *hangman.Game, channel string) error {
	body, _ := json.Marshal(map[string]any{"game": game, "channel": channel})
	return c.do(http.MethodPost, PostBotUpdateHangmanGameState, "", body, nil)
}

func (c *coreAPIClientImpl) RecordCommandUsage(ctx context.Context, counts []stats.UsageCount) error {
	body, err := json.Marshal(stats.UsageBatch{Counts: counts})
	if err != nil {
		return fmt.Errorf("marshal command usage: %w", err)
	}
	return c.doCtx(ctx, http.MethodPost, PostBotCommandUsage, "", body, nil)
}

func (c *coreAPIClientImpl) SlotsSpin(ctx context.Context, req slots.SpinRequest) (slots.SpinResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return slots.SpinResponse{}, fmt.Errorf("marshal slots spin: %w", err)
	}
	var resp slots.SpinResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotSlotsSpin, "", body, &resp); err != nil {
		return slots.SpinResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) CurrencyBalance(ctx context.Context, req slots.BalanceRequest) (slots.BalanceResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return slots.BalanceResponse{}, fmt.Errorf("marshal currency balance: %w", err)
	}
	var resp slots.BalanceResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotCurrencyBalance, "", body, &resp); err != nil {
		return slots.BalanceResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) SlotsRefill(ctx context.Context, req slots.RefillRequest) (slots.RefillResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return slots.RefillResponse{}, fmt.Errorf("marshal slots refill: %w", err)
	}
	var resp slots.RefillResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotSlotsRefill, "", body, &resp); err != nil {
		return slots.RefillResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) CurrencyTop(ctx context.Context, channelTwitchID string) (slots.LeaderboardResponse, error) {
	q := url.Values{}
	q.Set("channel_twitch_id", channelTwitchID)
	var resp slots.LeaderboardResponse
	if err := c.doCtx(ctx, http.MethodGet, GetBotCurrencyTop, q.Encode(), nil, &resp); err != nil {
		return slots.LeaderboardResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) RouletteSpin(ctx context.Context, req slots.RouletteSpinRequest) (slots.RouletteSpinResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return slots.RouletteSpinResponse{}, fmt.Errorf("marshal roulette spin: %w", err)
	}
	var resp slots.RouletteSpinResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotRouletteSpin, "", body, &resp); err != nil {
		return slots.RouletteSpinResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) GoalStatus(ctx context.Context, channelTwitchID string) (bitsgoals.StatusResponse, error) {
	q := url.Values{}
	q.Set("channel_twitch_id", channelTwitchID)
	var resp bitsgoals.StatusResponse
	if err := c.doCtx(ctx, http.MethodGet, GetBotGoal, q.Encode(), nil, &resp); err != nil {
		return bitsgoals.StatusResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) GoalCreate(ctx context.Context, req bitsgoals.CreateRequest) (bitsgoals.CreateResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return bitsgoals.CreateResponse{}, fmt.Errorf("marshal goal create: %w", err)
	}
	var resp bitsgoals.CreateResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotGoalCreate, "", body, &resp); err != nil {
		return bitsgoals.CreateResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) GoalCancel(ctx context.Context, channelTwitchID string) (bitsgoals.CancelResponse, error) {
	body, err := json.Marshal(bitsgoals.CancelRequest{ChannelTwitchID: channelTwitchID})
	if err != nil {
		return bitsgoals.CancelResponse{}, fmt.Errorf("marshal goal cancel: %w", err)
	}
	var resp bitsgoals.CancelResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotGoalCancel, "", body, &resp); err != nil {
		return bitsgoals.CancelResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) GoalAdd(ctx context.Context, req bitsgoals.AddRequest) (bitsgoals.AddResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return bitsgoals.AddResponse{}, fmt.Errorf("marshal goal add: %w", err)
	}
	var resp bitsgoals.AddResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotGoalAdd, "", body, &resp); err != nil {
		return bitsgoals.AddResponse{}, err
	}
	return resp, nil
}

// do executes a signed request and decodes the JSON response into `out`.
// Path is the route under /api (e.g. "/bot/channels"); query is the raw
// query string without leading "?". Body may be nil for GETs.
func (c *coreAPIClientImpl) PushOverlayCommand(ctx context.Context, req overlayrelay.CommandRequest) (overlayrelay.CommandResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return overlayrelay.CommandResponse{}, fmt.Errorf("marshal overlay command: %w", err)
	}
	var resp overlayrelay.CommandResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotOverlayCommand, "", body, &resp); err != nil {
		return overlayrelay.CommandResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) PushOverlayActivity(ctx context.Context, req overlayrelay.ActivityRequest) (overlayrelay.ActivityResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return overlayrelay.ActivityResponse{}, fmt.Errorf("marshal overlay activity: %w", err)
	}
	var resp overlayrelay.ActivityResponse
	if err := c.doCtx(ctx, http.MethodPost, PostBotOverlayActivity, "", body, &resp); err != nil {
		return overlayrelay.ActivityResponse{}, err
	}
	return resp, nil
}

func (c *coreAPIClientImpl) do(method, path, rawQuery string, body []byte, out any) error {
	return c.doCtx(context.Background(), method, path, rawQuery, body, out)
}

// doCtx is do with a caller context, for calls on the chat-reply path that
// need a tighter deadline than the client-wide timeout.
func (c *coreAPIClientImpl) doCtx(ctx context.Context, method, path, rawQuery string, body []byte, out any) error {
	full := c.baseURL + "/api" + path
	if rawQuery != "" {
		full += "?" + rawQuery
	}

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	canonical := fmt.Sprintf("%s\n/api%s\n%s\n%s\n%s", method, path, rawQuery, ts, body)
	mac := hmac.New(sha256.New, c.hmacKey)
	mac.Write([]byte(canonical))
	sig := hex.EncodeToString(mac.Sum(nil))

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, full, bodyReader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("X-Nivek-Timestamp", ts)
	req.Header.Set("X-Nivek-HMAC", sig)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("core-api %s %s: status %d: %s", method, path, resp.StatusCode, respBody)
	}
	if out != nil {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// ipv4OnlyTransport returns an http.Transport whose dialer forces "tcp4"
// (A-record-only resolution), bypassing Go's pure-Go resolver's behavior of
// firing AAAA + A in parallel and waiting for both. On the Pi-hosted bot,
// AAAA lookups for peanutbudderbot.com via the home router (192.168.1.1) hang ~10s
// before falling back to A, which fired the http.Client.Timeout *before* the
// request was ever sent — the surfaced error ("Client.Timeout exceeded while
// awaiting headers") masked the real DNS-level cause and consumed an entire
// debug session in 2026-06.
//
// We don't actually want IPv6 anywhere in the bot's outbound path: peanutbudderbot.com
// only has an A record (no AAAA), the Pi's residential network is v4-only,
// and Twitch IRC is reached via the chat client, not this transport. Forcing
// tcp4 has no behavioral cost for the bot and makes the binary robust against
// the resolver pathology regardless of build flags (CGO on/off) or env state
// (no GODEBUG=netdns=cgo dependency).
func ipv4OnlyTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network == "tcp" || network == "tcp6" {
			network = "tcp4"
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return transport
}
