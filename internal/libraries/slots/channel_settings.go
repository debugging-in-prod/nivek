package slots

// Dashboard settings: the broadcaster reads and writes their own
// nivek.channel_currency_settings row (currency name, amounts, odds, the
// enable switch and the channel points reward and rate).
//
// Validation here is stricter than ResolveSettings / ResolveChannelPointsSettings,
// which only clamp a bad stored row: a save that would be clamped or that the
// DB CHECKs would reject is refused with ErrInvalidRequest instead, so what the
// broadcaster saves is exactly what !slots, !roulette and the channel points
// credit use.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

const (
	// MaxOdds caps N in 1-in-N. slots_odds is an INTEGER; a larger N would
	// mean a spin practically never wins.
	MaxOdds = 1_000_000
	// MaxChannelPointsPerCoin caps the conversion rate. channel_points_per_coin
	// is an INTEGER, so the cap keeps the value inside int32.
	MaxChannelPointsPerCoin = int64(1_000_000_000)
	// MaxRewardIDLen bounds the channel points reward id. Twitch reward ids
	// are 36-character UUIDs.
	MaxRewardIDLen = 64
)

// rewardIDRe matches a Twitch custom reward id (a UUID) without assuming its
// exact layout: letters, digits, '-' and '_'.
var rewardIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ChannelSettings is every setting in a channel's
// nivek.channel_currency_settings row, as the dashboard shows and saves it.
// ChannelPointsRewardID is nil when buying coins with channel points is off.
type ChannelSettings struct {
	UnitName              string  `json:"unit_name"`
	StartBalance          int64   `json:"start_balance"`
	SlotsBet              int64   `json:"slots_bet"`
	SlotsOdds             int     `json:"slots_odds"`
	SlotsPayout           int64   `json:"slots_payout"`
	SlotsEnabled          bool    `json:"slots_enabled"`
	ChannelPointsRewardID *string `json:"channel_points_reward_id"`
	ChannelPointsPerCoin  int64   `json:"channel_points_per_coin"`
}

// DefaultChannelSettings is what a channel with no settings row gets: the same
// values as DefaultSettings and ResolveChannelPointsSettings (and the column
// defaults in database/init.sql), with channel points off.
func DefaultChannelSettings() ChannelSettings {
	d := DefaultSettings()
	return ChannelSettings{
		UnitName:             d.UnitName,
		StartBalance:         d.StartBalance,
		SlotsBet:             d.SlotsBet,
		SlotsOdds:            d.SlotsOdds,
		SlotsPayout:          d.SlotsPayout,
		SlotsEnabled:         d.SlotsEnabled,
		ChannelPointsPerCoin: DefaultChannelPointsPerCoin,
	}
}

// ChannelSettingsRequest is the body of the dashboard's PUT. It replaces the
// whole row, so every field is required except ChannelPointsRewardID, where
// missing, null and blank all mean "off". There is deliberately no channel
// field: the channel is the session user's.
type ChannelSettingsRequest struct {
	UnitName              *string `json:"unit_name"`
	StartBalance          *int64  `json:"start_balance"`
	SlotsBet              *int64  `json:"slots_bet"`
	SlotsOdds             *int64  `json:"slots_odds"`
	SlotsPayout           *int64  `json:"slots_payout"`
	SlotsEnabled          *bool   `json:"slots_enabled"`
	ChannelPointsRewardID *string `json:"channel_points_reward_id"`
	ChannelPointsPerCoin  *int64  `json:"channel_points_per_coin"`
}

// ChannelSettingsResponse is the response of the dashboard's GET and PUT.
// Configured is false when the channel has no row yet and Settings are the
// defaults.
type ChannelSettingsResponse struct {
	Settings   ChannelSettings `json:"settings"`
	Configured bool            `json:"configured"`
}

// NormalizeUnitName cleans a currency name like bitsgoals.NormalizeTitle:
// control characters become spaces, whitespace runs collapse, and the result
// is trimmed. It must then be 1..MaxUnitNameLen characters.
func NormalizeUnitName(s string) (string, error) {
	s = cleanUnitName(s)
	if s == "" || utf8.RuneCountInString(s) > MaxUnitNameLen {
		return "", invalid(fmt.Sprintf("unit_name must be 1-%d characters", MaxUnitNameLen))
	}
	return s, nil
}

// cleanUnitName turns control characters (and invalid UTF-8) into spaces,
// collapses whitespace runs and trims. NormalizeUnitName (a save) and
// ResolveSettings (a stored row, possibly edited by hand) share it, so a name
// with a stray control character is shown, used in chat and saved back the
// same way.
func cleanUnitName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// validRewardID reports whether id (already trimmed) is a reward id a save
// would accept: 1..MaxRewardIDLen of [A-Za-z0-9_-].
func validRewardID(id string) bool {
	return id != "" && len(id) <= MaxRewardIDLen && rewardIDRe.MatchString(id)
}

// NormalizeChannelSettingsRequest validates a dashboard save and returns the
// cleaned settings. Every failure wraps ErrInvalidRequest with a message that
// is safe to show the broadcaster.
func NormalizeChannelSettingsRequest(r ChannelSettingsRequest) (ChannelSettings, error) {
	var out ChannelSettings

	if r.UnitName == nil {
		return ChannelSettings{}, invalid("unit_name is required")
	}
	name, err := NormalizeUnitName(*r.UnitName)
	if err != nil {
		return ChannelSettings{}, err
	}
	out.UnitName = name

	switch {
	case r.StartBalance == nil:
		return ChannelSettings{}, invalid("start_balance is required")
	case *r.StartBalance < 0 || *r.StartBalance > MaxAmount:
		return ChannelSettings{}, invalid(fmt.Sprintf("start_balance must be 0-%d", MaxAmount))
	}
	out.StartBalance = *r.StartBalance

	switch {
	case r.SlotsBet == nil:
		return ChannelSettings{}, invalid("slots_bet is required")
	case *r.SlotsBet < 1 || *r.SlotsBet > MaxAmount:
		return ChannelSettings{}, invalid(fmt.Sprintf("slots_bet must be 1-%d", MaxAmount))
	}
	out.SlotsBet = *r.SlotsBet

	switch {
	case r.SlotsOdds == nil:
		return ChannelSettings{}, invalid("slots_odds is required")
	case *r.SlotsOdds < MinOdds || *r.SlotsOdds > MaxOdds:
		return ChannelSettings{}, invalid(fmt.Sprintf("slots_odds must be %d-%d (a spin wins 1 time in N)", MinOdds, MaxOdds))
	}
	out.SlotsOdds = int(*r.SlotsOdds)

	switch {
	case r.SlotsPayout == nil:
		return ChannelSettings{}, invalid("slots_payout is required")
	case *r.SlotsPayout < 0 || *r.SlotsPayout > MaxAmount:
		return ChannelSettings{}, invalid(fmt.Sprintf("slots_payout must be 0-%d", MaxAmount))
	}
	out.SlotsPayout = *r.SlotsPayout

	if r.SlotsEnabled == nil {
		return ChannelSettings{}, invalid("slots_enabled is required")
	}
	out.SlotsEnabled = *r.SlotsEnabled

	if r.ChannelPointsRewardID != nil {
		id := strings.TrimSpace(*r.ChannelPointsRewardID)
		switch {
		case id == "":
			// Blank means off, stored as NULL.
		case len(id) > MaxRewardIDLen:
			return ChannelSettings{}, invalid(fmt.Sprintf("channel_points_reward_id must be at most %d characters", MaxRewardIDLen))
		case !rewardIDRe.MatchString(id):
			return ChannelSettings{}, invalid("channel_points_reward_id may only use letters, digits, - and _")
		default:
			out.ChannelPointsRewardID = &id
		}
	}

	switch {
	case r.ChannelPointsPerCoin == nil:
		return ChannelSettings{}, invalid("channel_points_per_coin is required")
	case *r.ChannelPointsPerCoin < 1 || *r.ChannelPointsPerCoin > MaxChannelPointsPerCoin:
		return ChannelSettings{}, invalid(fmt.Sprintf("channel_points_per_coin must be 1-%d", MaxChannelPointsPerCoin))
	}
	out.ChannelPointsPerCoin = *r.ChannelPointsPerCoin

	return out, nil
}

// resolveChannelSettings turns a stored row into what the bot actually uses,
// with the same clamping as ResolveSettings and ResolveChannelPointsSettings,
// so the dashboard never shows a value the bot would not apply.
//
// Those resolvers clamp to the same bounds a save accepts, so a row edited by
// hand to an out-of-range value (odds above MaxOdds, a rate above
// MaxChannelPointsPerCoin, a malformed reward id, control characters in the
// name, a too-long name) is shown as a value the broadcaster can save back
// unchanged instead of one the PUT would refuse with 400.
func resolveChannelSettings(row ChannelSettings) ChannelSettings {
	s := ResolveSettings(Settings{
		UnitName:     row.UnitName,
		StartBalance: row.StartBalance,
		SlotsBet:     row.SlotsBet,
		SlotsOdds:    row.SlotsOdds,
		SlotsPayout:  row.SlotsPayout,
		SlotsEnabled: row.SlotsEnabled,
	}, true)
	var rewardID string
	if row.ChannelPointsRewardID != nil {
		rewardID = *row.ChannelPointsRewardID
	}
	cp := ResolveChannelPointsSettings(ChannelPointsSettings{RewardID: rewardID, PointsPerCoin: row.ChannelPointsPerCoin}, true)
	out := ChannelSettings{
		UnitName:             s.UnitName,
		StartBalance:         s.StartBalance,
		SlotsBet:             s.SlotsBet,
		SlotsOdds:            s.SlotsOdds,
		SlotsPayout:          s.SlotsPayout,
		SlotsEnabled:         s.SlotsEnabled,
		ChannelPointsPerCoin: cp.PointsPerCoin,
	}
	if cp.RewardID != "" {
		id := cp.RewardID
		out.ChannelPointsRewardID = &id
	}
	return out
}

// SettingsStore is the database side of the dashboard settings. dbStore
// implements it; endpoint tests substitute an in-memory fake.
type SettingsStore interface {
	// LoadChannelSettings returns the channel's whole settings row; found is
	// false when the channel has none.
	LoadChannelSettings(ctx context.Context, channelTwitchID string) (row ChannelSettings, found bool, err error)
	// UpsertChannelSettings inserts or replaces the channel's settings row and
	// returns the stored row.
	UpsertChannelSettings(ctx context.Context, channelTwitchID string, s ChannelSettings) (ChannelSettings, error)
}

// NivekCurrencySettingsService reads and saves one channel's currency and
// slots settings for the dashboard.
type NivekCurrencySettingsService interface {
	// Get returns the channel's settings as the bot applies them, or the
	// defaults (Configured false) when it has no row.
	Get(ctx context.Context, channelTwitchID string) (ChannelSettingsResponse, error)
	// Save validates r (ErrInvalidRequest on bad input, with nothing written)
	// and upserts the channel's row.
	Save(ctx context.Context, channelTwitchID string, r ChannelSettingsRequest) (ChannelSettingsResponse, error)
}

type currencySettingsService struct {
	store SettingsStore
}

// NewCurrencySettingsService builds the production service over Postgres.
func NewCurrencySettingsService(svc nivek.NivekService) NivekCurrencySettingsService {
	return NewCurrencySettingsServiceWithStore(&dbStore{sess: svc.Postgres().GetDefaultConnection()})
}

// NewCurrencySettingsServiceWithStore builds the service over any store
// (tests use an in-memory one).
func NewCurrencySettingsServiceWithStore(store SettingsStore) NivekCurrencySettingsService {
	return &currencySettingsService{store: store}
}

func (s *currencySettingsService) Get(ctx context.Context, channelTwitchID string) (ChannelSettingsResponse, error) {
	if err := ValidateChannelID(channelTwitchID); err != nil {
		return ChannelSettingsResponse{}, err
	}
	row, found, err := s.store.LoadChannelSettings(ctx, channelTwitchID)
	if err != nil {
		return ChannelSettingsResponse{}, err
	}
	if !found {
		return ChannelSettingsResponse{Settings: DefaultChannelSettings(), Configured: false}, nil
	}
	return ChannelSettingsResponse{Settings: resolveChannelSettings(row), Configured: true}, nil
}

func (s *currencySettingsService) Save(ctx context.Context, channelTwitchID string, r ChannelSettingsRequest) (ChannelSettingsResponse, error) {
	if err := ValidateChannelID(channelTwitchID); err != nil {
		return ChannelSettingsResponse{}, err
	}
	clean, err := NormalizeChannelSettingsRequest(r)
	if err != nil {
		return ChannelSettingsResponse{}, err
	}
	stored, err := s.store.UpsertChannelSettings(ctx, channelTwitchID, clean)
	if err != nil {
		return ChannelSettingsResponse{}, err
	}
	return ChannelSettingsResponse{Settings: resolveChannelSettings(stored), Configured: true}, nil
}

const channelSettingsColumns = `unit_name, start_balance, slots_bet, slots_odds, slots_payout, slots_enabled,
		       channel_points_reward_id, channel_points_per_coin`

func scanChannelSettings(row interface{ Scan(...any) error }) (ChannelSettings, error) {
	var (
		out      ChannelSettings
		rewardID sql.NullString
	)
	if err := row.Scan(&out.UnitName, &out.StartBalance, &out.SlotsBet, &out.SlotsOdds, &out.SlotsPayout,
		&out.SlotsEnabled, &rewardID, &out.ChannelPointsPerCoin); err != nil {
		return ChannelSettings{}, err
	}
	if rewardID.Valid {
		id := rewardID.String
		out.ChannelPointsRewardID = &id
	}
	return out, nil
}

func (s *dbStore) LoadChannelSettings(ctx context.Context, channelTwitchID string) (ChannelSettings, bool, error) {
	q := `SELECT ` + channelSettingsColumns + `
		  FROM nivek.channel_currency_settings
		 WHERE channel_twitch_id = $1`
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID)
	if err != nil {
		return ChannelSettings{}, false, fmt.Errorf("load channel settings %s: %w", channelTwitchID, err)
	}
	out, err := scanChannelSettings(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ChannelSettings{}, false, nil
		}
		return ChannelSettings{}, false, fmt.Errorf("load channel settings %s: %w", channelTwitchID, err)
	}
	return out, true, nil
}

func (s *dbStore) UpsertChannelSettings(ctx context.Context, channelTwitchID string, in ChannelSettings) (ChannelSettings, error) {
	q := `
		INSERT INTO nivek.channel_currency_settings
		       (channel_twitch_id, unit_name, start_balance, slots_bet, slots_odds, slots_payout, slots_enabled,
		        channel_points_reward_id, channel_points_per_coin, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
		ON CONFLICT (channel_twitch_id) DO UPDATE SET
		       unit_name                = EXCLUDED.unit_name,
		       start_balance            = EXCLUDED.start_balance,
		       slots_bet                = EXCLUDED.slots_bet,
		       slots_odds               = EXCLUDED.slots_odds,
		       slots_payout             = EXCLUDED.slots_payout,
		       slots_enabled            = EXCLUDED.slots_enabled,
		       channel_points_reward_id = EXCLUDED.channel_points_reward_id,
		       channel_points_per_coin  = EXCLUDED.channel_points_per_coin,
		       updated_at               = now()
		RETURNING ` + channelSettingsColumns
	var rewardID sql.NullString
	if in.ChannelPointsRewardID != nil {
		rewardID = sql.NullString{String: *in.ChannelPointsRewardID, Valid: true}
	}
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID, in.UnitName, in.StartBalance, in.SlotsBet,
		in.SlotsOdds, in.SlotsPayout, in.SlotsEnabled, rewardID, in.ChannelPointsPerCoin)
	if err != nil {
		return ChannelSettings{}, fmt.Errorf("upsert channel settings %s: %w", channelTwitchID, err)
	}
	out, err := scanChannelSettings(row)
	if err != nil {
		return ChannelSettings{}, fmt.Errorf("upsert channel settings %s: %w", channelTwitchID, err)
	}
	return out, nil
}
