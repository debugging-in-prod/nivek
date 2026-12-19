package slots

// Channel points buy coins.
//
// A streamer can opt in by naming one of their Twitch channel-point custom
// rewards in nivek.channel_currency_settings:
//
//	channel_points_reward_id  TEXT NULL     -- the Twitch reward id; NULL/blank = off
//	channel_points_per_coin   INTEGER NOT NULL DEFAULT 100 CHECK (> 0)
//
// When a viewer redeems exactly that reward, core-api's overlay EventSub
// webhook calls CreditRedemption. No overlay device is needed: core-api keeps
// the channel's redemption subscription for as long as the reward id is set
// (cmd/core-api/endpoints/overlay/eventsub_subs.go). CreditRedemption credits
//
//	coins = floor(reward_cost / channel_points_per_coin)
//
// of the channel's currency to the viewer, computed from the cost carried in
// the redemption event (what the viewer actually paid). The remainder is
// discarded. A cost below the rate credits nothing (StatusRedemptionBelowRate).
// Only redemptions whose status is "unfulfilled" or "fulfilled" are credited.
//
// Twitch cannot credit channel points, so this only ever reads redemptions;
// it never refunds, fulfils or cancels them, and it posts nothing to chat.
//
// The credit is idempotent per (channel, redemption id): the ledger row is
// inserted with ON CONFLICT DO NOTHING against the partial unique index
// channel_currency_ledger_redemption_uniq, and the balance changes only when
// that row was actually inserted, in the same transaction. A Twitch retry, a
// replayed delivery, or two concurrent deliveries of one redemption credit it
// exactly once.
//
// Whether slots are enabled (slots_enabled) does not matter here: the reward
// setting is its own opt-in.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

const (
	// ReasonChannelPointsRedemption is the ledger reason of a channel-point
	// redemption credit. reason is unconstrained TEXT, so it needs no CHECK
	// change.
	ReasonChannelPointsRedemption = "channel_points_redemption"

	// DefaultChannelPointsPerCoin is the conversion rate when the stored rate is
	// missing or out of range: 100 channel points buy 1 coin.
	DefaultChannelPointsPerCoin = int64(100)

	// maxRedemptionIDLen bounds the redemption id. Twitch's are 36-char UUIDs;
	// anything far longer is not one and is ignored rather than stored.
	maxRedemptionIDLen = 128
)

// Twitch redemption statuses that are credited. "canceled" (and anything
// unknown) is not.
const (
	RedemptionStatusUnfulfilled = "unfulfilled"
	RedemptionStatusFulfilled   = "fulfilled"
)

// CreditRedemption statuses. Only StatusRedemptionCredited changes anything.
const (
	// StatusRedemptionCredited: coins were credited and the ledger row written.
	StatusRedemptionCredited = "credited"
	// StatusRedemptionAlreadyCredited: this (channel, redemption id) was
	// credited before; nothing changed.
	StatusRedemptionAlreadyCredited = "already_credited"
	// StatusRedemptionNotConfigured: the channel has no settings row or no
	// reward id (the feature is off); nothing was touched.
	StatusRedemptionNotConfigured = "not_configured"
	// StatusRedemptionOtherReward: the feature is on but this is a different
	// reward; nothing was touched.
	StatusRedemptionOtherReward = "other_reward"
	// StatusRedemptionIgnored: the redemption is not creditable (canceled or
	// unknown status, missing user/reward/redemption id, cost <= 0, oversize
	// ids); nothing was touched.
	StatusRedemptionIgnored = "ignored"
	// StatusRedemptionBelowRate: the reward costs less than one coin at the
	// channel's rate (a streamer misconfiguration); nothing was touched.
	StatusRedemptionBelowRate = "below_rate"
)

// ErrSchemaNotMigrated means the channel-points columns do not exist yet
// (database/prod-apply-channel-points-coins.sql has not been applied). No
// channel can have opted in before that, so callers can treat it as "off".
var ErrSchemaNotMigrated = errors.New("channel points schema not migrated")

// pgUndefinedColumn is the SQLSTATE for "column does not exist".
const pgUndefinedColumn = "42703"

// ChannelPointsSettings is the channel-points part of a settings row.
type ChannelPointsSettings struct {
	// RewardID is the Twitch custom reward id that buys coins; empty = off.
	RewardID string
	// PointsPerCoin is how many channel points buy one coin.
	PointsPerCoin int64
}

// ResolveChannelPointsSettings turns a stored row (or none) into usable
// settings. No row, or a blank reward id, means the feature is off (empty
// RewardID). So does a malformed reward id (longer than MaxRewardIDLen or with
// characters other than [A-Za-z0-9_-]), which only a hand edit can store: a
// Twitch reward id is a UUID, so such a value could never match a redemption
// anyway. The rate is clamped like the other amounts: <= 0 (which the DB CHECK
// forbids anyway) falls back to the default, and it never exceeds
// MaxChannelPointsPerCoin, the most a dashboard save accepts.
func ResolveChannelPointsSettings(row ChannelPointsSettings, found bool) ChannelPointsSettings {
	if !found {
		return ChannelPointsSettings{PointsPerCoin: DefaultChannelPointsPerCoin}
	}
	out := row
	out.RewardID = strings.TrimSpace(out.RewardID)
	if out.RewardID != "" && !validRewardID(out.RewardID) {
		out.RewardID = ""
	}
	if out.PointsPerCoin <= 0 {
		out.PointsPerCoin = DefaultChannelPointsPerCoin
	}
	if out.PointsPerCoin > MaxChannelPointsPerCoin {
		out.PointsPerCoin = MaxChannelPointsPerCoin
	}
	return out
}

// ChannelPointsCoins converts a reward cost into coins at pointsPerCoin:
// floor(cost / pointsPerCoin), capped at MaxAmount. remainder is the
// discarded cost % pointsPerCoin. A non-positive cost or rate gives 0, 0.
func ChannelPointsCoins(cost, pointsPerCoin int64) (coins, remainder int64) {
	if cost <= 0 || pointsPerCoin <= 0 {
		return 0, 0
	}
	coins = cost / pointsPerCoin
	remainder = cost % pointsPerCoin
	if coins > MaxAmount {
		coins = MaxAmount
	}
	return coins, remainder
}

// RedemptionCredit is one channel-point redemption as read from the EventSub
// event.
type RedemptionCredit struct {
	ChannelTwitchID string // broadcaster_user_id
	ChatterTwitchID string // user_id
	ChatterLogin    string // user_login
	RedemptionID    string // event.id
	RewardID        string // event.reward.id
	RewardCost      int64  // event.reward.cost: what the viewer paid
	Status          string // event.status
}

// RedemptionCreditResult is the outcome of CreditRedemption. Coins is what was
// credited (0 unless StatusRedemptionCredited). Balance is the balance after
// the call, only meaningful for credited / already_credited. Remainder is the
// discarded cost % rate (set whenever the conversion was computed), and
// PointsPerCoin the rate used, so the caller can warn about odd costs.
type RedemptionCreditResult struct {
	Status        string
	Coins         int64
	Balance       int64
	Remainder     int64
	PointsPerCoin int64
	UnitName      string
}

// NivekChannelPointsService credits nivek coins for channel-point redemptions.
// It is the same implementation as NivekSlotsService (same store, same
// ledger), exposed through its own small interface.
type NivekChannelPointsService interface {
	// CreditRedemption credits coins for one redemption if the channel opted
	// in and r is the configured reward. Idempotent per (channel, redemption
	// id). A non-nil error is a store failure worth retrying; every "do
	// nothing" outcome is a status with a nil error.
	CreditRedemption(ctx context.Context, r RedemptionCredit) (RedemptionCreditResult, error)
	// RewardConfigured reports whether the channel has opted in: it has a
	// settings row whose reward id resolves to a usable one (see
	// ResolveChannelPointsSettings). core-api uses it to decide whether the
	// channel needs a redemption EventSub subscription without an overlay
	// device. ErrSchemaNotMigrated (wrapped) means the columns do not exist yet.
	RewardConfigured(ctx context.Context, channelTwitchID string) (bool, error)
	// RewardChannels returns, sorted, every channel that has opted in (same
	// rule as RewardConfigured). It is the set core-api keeps a redemption
	// subscription for, on top of broadcasters with an active overlay device.
	// ErrSchemaNotMigrated (wrapped) means the columns do not exist yet.
	RewardChannels(ctx context.Context) ([]string, error)
}

// NewChannelPointsService builds the production channel-points service.
func NewChannelPointsService(svc nivek.NivekService) NivekChannelPointsService {
	return newService(NewStore(svc.Postgres().GetDefaultConnection()), CryptoRoller{}, time.Now, NewSpinID)
}

// NewChannelPointsServiceWithStore builds the channel-points service over any
// Store. core-api's webhook tests use it with an in-memory store, so the real
// credit rules run behind the real handler without a database.
func NewChannelPointsServiceWithStore(store Store) NivekChannelPointsService {
	return newService(store, CryptoRoller{}, time.Now, NewSpinID)
}

// creditable reports whether r carries everything a credit needs. It does no
// I/O, so an uncreditable event never reaches the database.
func (r RedemptionCredit) creditable() bool {
	switch {
	case r.Status != RedemptionStatusUnfulfilled && r.Status != RedemptionStatusFulfilled:
		return false
	case strings.TrimSpace(r.ChannelTwitchID) == "" || len(r.ChannelTwitchID) > MaxIDLen:
		return false
	case strings.TrimSpace(r.ChatterTwitchID) == "" || len(r.ChatterTwitchID) > MaxIDLen:
		return false
	case len(r.ChatterLogin) > MaxLoginLen:
		return false
	case strings.TrimSpace(r.RewardID) == "":
		return false
	case strings.TrimSpace(r.RedemptionID) == "" || len(r.RedemptionID) > maxRedemptionIDLen:
		return false
	case r.RewardCost <= 0:
		return false
	}
	return true
}

func (s *nivekSlotsServiceImpl) CreditRedemption(ctx context.Context, r RedemptionCredit) (RedemptionCreditResult, error) {
	if !r.creditable() {
		return RedemptionCreditResult{Status: StatusRedemptionIgnored}, nil
	}

	row, found, err := s.store.LoadChannelPointsSettings(ctx, r.ChannelTwitchID)
	if err != nil {
		return RedemptionCreditResult{}, err
	}
	cp := ResolveChannelPointsSettings(row, found)
	if cp.RewardID == "" {
		// Opt-in: no row and no reward id both mean the feature is off, and an
		// off feature creates nothing (no balance row, no ledger row).
		return RedemptionCreditResult{Status: StatusRedemptionNotConfigured}, nil
	}
	if r.RewardID != cp.RewardID {
		return RedemptionCreditResult{Status: StatusRedemptionOtherReward}, nil
	}

	coins, remainder := ChannelPointsCoins(r.RewardCost, cp.PointsPerCoin)
	base := RedemptionCreditResult{Remainder: remainder, PointsPerCoin: cp.PointsPerCoin}
	if coins < 1 {
		base.Status = StatusRedemptionBelowRate
		return base, nil
	}

	settings, err := s.Settings(ctx, r.ChannelTwitchID)
	if err != nil {
		return RedemptionCreditResult{}, err
	}
	base.UnitName = settings.UnitName

	redemptionID := r.RedemptionID
	var result RedemptionCreditResult
	err = s.store.InTx(ctx, func(tx Tx) error {
		// Reset per attempt: the store may retry fn.
		result = base

		balance, err := ensureAndLock(tx, r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin, settings.StartBalance)
		if err != nil {
			return err
		}

		credited := saturatingAdd(balance, coins)
		// The delta is what was actually credited, so the ledger always sums
		// to the balance even in the saturating case.
		delta := credited - balance
		inserted, err := tx.AppendRedemptionLedger(LedgerEntry{
			ChannelTwitchID: r.ChannelTwitchID,
			ChatterTwitchID: r.ChatterTwitchID,
			Delta:           delta,
			BalanceAfter:    credited,
			Reason:          ReasonChannelPointsRedemption,
			RedemptionID:    &redemptionID,
		})
		if err != nil {
			return err
		}
		if !inserted {
			// Already credited by an earlier (or concurrent, now committed)
			// delivery: leave the balance alone.
			result.Status = StatusRedemptionAlreadyCredited
			result.Balance = balance
			return nil
		}
		if err := tx.SetBalance(r.ChannelTwitchID, r.ChatterTwitchID, r.ChatterLogin, credited); err != nil {
			return err
		}
		result.Status = StatusRedemptionCredited
		result.Coins = delta
		result.Balance = credited
		return nil
	})
	if err != nil {
		return RedemptionCreditResult{}, fmt.Errorf("channel points credit %s/%s redemption %s: %w", r.ChannelTwitchID, r.ChatterTwitchID, r.RedemptionID, err)
	}
	return result, nil
}

func (s *nivekSlotsServiceImpl) RewardConfigured(ctx context.Context, channelTwitchID string) (bool, error) {
	if strings.TrimSpace(channelTwitchID) == "" {
		return false, nil
	}
	row, found, err := s.store.LoadChannelPointsSettings(ctx, channelTwitchID)
	if err != nil {
		return false, err
	}
	return ResolveChannelPointsSettings(row, found).RewardID != "", nil
}

func (s *nivekSlotsServiceImpl) RewardChannels(ctx context.Context) ([]string, error) {
	rewards, err := s.store.ChannelPointsRewards(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rewards))
	for channel, rewardID := range rewards {
		if strings.TrimSpace(channel) == "" {
			continue
		}
		if ResolveChannelPointsSettings(ChannelPointsSettings{RewardID: rewardID, PointsPerCoin: DefaultChannelPointsPerCoin}, true).RewardID == "" {
			continue
		}
		out = append(out, channel)
	}
	sort.Strings(out)
	return out, nil
}

// ChannelPointsRewards returns channel_twitch_id -> raw reward id for every
// settings row with a non-blank reward id. RewardChannels applies the
// validity rule on top.
func (s *dbStore) ChannelPointsRewards(ctx context.Context) (map[string]string, error) {
	const q = `
		SELECT channel_twitch_id, channel_points_reward_id
		  FROM nivek.channel_currency_settings
		 WHERE channel_points_reward_id IS NOT NULL
		   AND btrim(channel_points_reward_id) <> ''`
	rows, err := s.sess.SQL().QueryContext(ctx, q)
	if err != nil {
		return nil, channelPointsSettingsErr("(all)", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var channel, rewardID string
		if err := rows.Scan(&channel, &rewardID); err != nil {
			return nil, channelPointsSettingsErr("(all)", err)
		}
		out[channel] = rewardID
	}
	if err := rows.Err(); err != nil {
		return nil, channelPointsSettingsErr("(all)", err)
	}
	return out, nil
}

func (s *dbStore) LoadChannelPointsSettings(ctx context.Context, channelTwitchID string) (ChannelPointsSettings, bool, error) {
	const q = `
		SELECT channel_points_reward_id, channel_points_per_coin
		  FROM nivek.channel_currency_settings
		 WHERE channel_twitch_id = $1`
	row, err := s.sess.SQL().QueryRowContext(ctx, q, channelTwitchID)
	if err != nil {
		return ChannelPointsSettings{}, false, channelPointsSettingsErr(channelTwitchID, err)
	}
	var (
		rewardID sql.NullString
		perCoin  int64
	)
	if err := row.Scan(&rewardID, &perCoin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ChannelPointsSettings{}, false, nil
		}
		return ChannelPointsSettings{}, false, channelPointsSettingsErr(channelTwitchID, err)
	}
	return ChannelPointsSettings{RewardID: rewardID.String, PointsPerCoin: perCoin}, true, nil
}

// channelPointsSettingsErr wraps a settings read failure, marking the
// "migration not applied yet" case with ErrSchemaNotMigrated.
func channelPointsSettingsErr(channelTwitchID string, err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == pgUndefinedColumn {
		return fmt.Errorf("load channel points settings %s: %w: %w", channelTwitchID, ErrSchemaNotMigrated, err)
	}
	return fmt.Errorf("load channel points settings %s: %w", channelTwitchID, err)
}

func (t *dbTx) AppendRedemptionLedger(e LedgerEntry) (bool, error) {
	if e.RedemptionID == nil || strings.TrimSpace(*e.RedemptionID) == "" {
		return false, fmt.Errorf("append redemption ledger %s/%s: empty redemption id", e.ChannelTwitchID, e.ChatterTwitchID)
	}
	// The conflict target is the partial unique index
	// channel_currency_ledger_redemption_uniq. A concurrent insert of the same
	// key blocks until the other transaction ends, then does nothing, so
	// RETURNING yields a row only for the one insert that won.
	const q = `
		INSERT INTO nivek.channel_currency_ledger
		       (channel_twitch_id, chatter_twitch_id, delta, balance_after, reason, spin_id, redemption_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (channel_twitch_id, redemption_id) WHERE redemption_id IS NOT NULL DO NOTHING
		RETURNING id`
	row, err := t.sess.SQL().QueryRowContext(t.ctx, q,
		e.ChannelTwitchID, e.ChatterTwitchID, e.Delta, e.BalanceAfter, e.Reason, e.SpinID, *e.RedemptionID)
	if err != nil {
		return false, fmt.Errorf("append redemption ledger %s/%s: %w", e.ChannelTwitchID, e.ChatterTwitchID, err)
	}
	var id int64
	if err := row.Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("append redemption ledger %s/%s: %w", e.ChannelTwitchID, e.ChatterTwitchID, err)
	}
	return true, nil
}
