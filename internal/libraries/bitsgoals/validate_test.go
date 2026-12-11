package bitsgoals

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
)

func TestValidateGoal(t *testing.T) {
	tests := []struct {
		name      string
		channel   string
		title     string
		target    int64
		effectKey string
		ok        bool
	}{
		{"valid", "123", "Confetti", 500, "confetti", true},
		{"empty effect key allowed", "123", "Confetti", 1, "", true},
		{"max title runes", "123", strings.Repeat("é", MaxTitleLen), MaxTarget, "", true},
		{"empty channel", "", "Confetti", 500, "", false},
		{"long channel", strings.Repeat("1", MaxIDLen+1), "Confetti", 500, "", false},
		{"empty title", "123", "", 500, "", false},
		{"long title", "123", strings.Repeat("a", MaxTitleLen+1), 500, "", false},
		{"zero target", "123", "Confetti", 0, "", false},
		{"negative target", "123", "Confetti", -5, "", false},
		{"target over cap", "123", "Confetti", MaxTarget + 1, "", false},
		{"long effect key", "123", "Confetti", 500, strings.Repeat("k", MaxEffectKeyLen+1), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateGoal(tc.channel, tc.title, tc.target, tc.effectKey)
			if tc.ok && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestValidateContribution(t *testing.T) {
	valid := Contribution{GoalID: 1, SourceEventID: "evt-1", ChatterTwitchID: "u1", ChatterLogin: "alice", Bits: 100, Source: SourceCheer}
	tests := []struct {
		name   string
		mutate func(c *Contribution)
		ok     bool
	}{
		{"valid cheer", func(c *Contribution) {}, true},
		{"valid power_up", func(c *Contribution) { c.Source = SourcePowerUp }, true},
		{"valid extension", func(c *Contribution) { c.Source = SourceExtension }, true},
		{"empty login allowed", func(c *Contribution) { c.ChatterLogin = "" }, true},
		{"zero goal id", func(c *Contribution) { c.GoalID = 0 }, false},
		{"empty event id", func(c *Contribution) { c.SourceEventID = "" }, false},
		{"blank event id", func(c *Contribution) { c.SourceEventID = "  " }, false},
		{"long event id", func(c *Contribution) { c.SourceEventID = strings.Repeat("e", MaxSourceEventIDLen+1) }, false},
		{"empty chatter id", func(c *Contribution) { c.ChatterTwitchID = "" }, false},
		{"long chatter id", func(c *Contribution) { c.ChatterTwitchID = strings.Repeat("1", MaxIDLen+1) }, false},
		{"long login", func(c *Contribution) { c.ChatterLogin = strings.Repeat("a", MaxLoginLen+1) }, false},
		{"zero bits", func(c *Contribution) { c.Bits = 0 }, false},
		{"negative bits", func(c *Contribution) { c.Bits = -1 }, false},
		{"bits over cap", func(c *Contribution) { c.Bits = MaxBits + 1 }, false},
		{"unknown source", func(c *Contribution) { c.Source = "sub" }, false},
		{"empty source", func(c *Contribution) { c.Source = "" }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			tc.mutate(&c)
			err := validateContribution(c)
			if tc.ok && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestIsActiveGoalConflict(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		// pgx (the driver conman actually uses) surfaces *pgconn.PgError.
		{"pgx active index violation", &pgconn.PgError{Severity: "ERROR", Code: pgUniqueViolation, ConstraintName: activeGoalIndex, Message: `duplicate key value violates unique constraint "` + activeGoalIndex + `"`}, true},
		{"pgx wrapped", fmt.Errorf("insert: %w", &pgconn.PgError{Code: pgUniqueViolation, ConstraintName: activeGoalIndex}), true},
		{"pgx other unique index", &pgconn.PgError{Code: pgUniqueViolation, ConstraintName: "bits_goal_pkey"}, false},
		{"pgx other code", &pgconn.PgError{Code: "23514", ConstraintName: activeGoalIndex}, false},
		{"pq active index violation", &pq.Error{Code: pgUniqueViolation, Constraint: activeGoalIndex}, true},
		{"pq wrapped", fmt.Errorf("insert: %w", &pq.Error{Code: pgUniqueViolation, Constraint: activeGoalIndex}), true},
		{"pq other unique index", &pq.Error{Code: pgUniqueViolation, Constraint: "bits_goal_pkey"}, false},
		{"pq other code", &pq.Error{Code: "23514", Constraint: activeGoalIndex}, false},
		// Text fallback: the exact message seen in CI, with the type lost.
		{"text fallback", errors.New(`ERROR: duplicate key value violates unique constraint "` + activeGoalIndex + `" (SQLSTATE 23505)`), true},
		{"text other index", errors.New(`ERROR: duplicate key value violates unique constraint "bits_goal_pkey" (SQLSTATE 23505)`), false},
		{"text index name but other code", errors.New(`ERROR: something about "` + activeGoalIndex + `" (SQLSTATE 23514)`), false},
		{"plain error", errors.New("boom"), false},
		{"nil", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isActiveGoalConflict(tc.err); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Invalid input is rejected before any SQL runs, so a nil session is never
// touched.
func TestStoreRejectsInvalidInputWithoutDB(t *testing.T) {
	s := &dbStore{}
	if _, err := s.CreateGoal(t.Context(), "123", "   ", 100, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank title: err = %v, want ErrInvalid", err)
	}
	tx := &dbTx{ctx: t.Context()}
	if _, err := tx.AddContribution(Contribution{GoalID: 1, SourceEventID: "e", ChatterTwitchID: "u", Bits: 1, Source: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad source: err = %v, want ErrInvalid", err)
	}
	got, err := s.TopContributors(t.Context(), 1, 0)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("limit 0 = %v, %v; want empty non-nil", got, err)
	}
}

func TestNormalizeCreateRequest(t *testing.T) {
	valid := CreateRequest{ChannelTwitchID: "123", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"}
	tests := []struct {
		name   string
		mutate func(r *CreateRequest)
		want   *CreateRequest // nil = ErrInvalid expected
	}{
		{"valid", func(*CreateRequest) {}, &valid},
		{"effect lowercased and trimmed", func(r *CreateRequest) { r.EffectKey = "  Chaos_Mode-2 " },
			&CreateRequest{ChannelTwitchID: "123", Target: 500, EffectKey: "chaos_mode-2", Title: "Chaos Mode"}},
		{"title control chars stripped, spaces collapsed", func(r *CreateRequest) { r.Title = "\t Chaos\x00\nMode \u0007 " },
			&CreateRequest{ChannelTwitchID: "123", Target: 500, EffectKey: "chaos", Title: "Chaos Mode"}},
		{"max title runes", func(r *CreateRequest) { r.Title = strings.Repeat("é", MaxTitleLen) },
			&CreateRequest{ChannelTwitchID: "123", Target: 500, EffectKey: "chaos", Title: strings.Repeat("é", MaxTitleLen)}},
		{"max target and key", func(r *CreateRequest) { r.Target, r.EffectKey = MaxTarget, strings.Repeat("k", MaxEffectKeyLen) },
			&CreateRequest{ChannelTwitchID: "123", Target: MaxTarget, EffectKey: strings.Repeat("k", MaxEffectKeyLen), Title: "Chaos Mode"}},
		{"empty channel", func(r *CreateRequest) { r.ChannelTwitchID = "" }, nil},
		{"long channel", func(r *CreateRequest) { r.ChannelTwitchID = strings.Repeat("1", MaxIDLen+1) }, nil},
		{"zero target", func(r *CreateRequest) { r.Target = 0 }, nil},
		{"negative target", func(r *CreateRequest) { r.Target = -1 }, nil},
		{"target over cap", func(r *CreateRequest) { r.Target = MaxTarget + 1 }, nil},
		{"empty effect", func(r *CreateRequest) { r.EffectKey = "  " }, nil},
		{"effect with space", func(r *CreateRequest) { r.EffectKey = "chaos mode" }, nil},
		{"effect with punctuation", func(r *CreateRequest) { r.EffectKey = "chaos!" }, nil},
		{"effect non-ascii", func(r *CreateRequest) { r.EffectKey = "chäos" }, nil},
		{"effect too long", func(r *CreateRequest) { r.EffectKey = strings.Repeat("k", MaxEffectKeyLen+1) }, nil},
		{"empty title", func(r *CreateRequest) { r.Title = "" }, nil},
		{"control-only title", func(r *CreateRequest) { r.Title = "\n\t\x00" }, nil},
		{"long title", func(r *CreateRequest) { r.Title = strings.Repeat("a", MaxTitleLen+1) }, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := valid
			tc.mutate(&r)
			got, err := NormalizeCreateRequest(r)
			if tc.want == nil {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("err = %v, want ErrInvalid", err)
				}
				return
			}
			if err != nil || got != *tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, *tc.want)
			}
		})
	}
}

func TestContributorLabel(t *testing.T) {
	anon := newContributor(AnonymousChatterID, "ignored", 60)
	if !anon.Anonymous || anon.ChatterLogin != "" || anon.Bits != 60 || anon.DisplayName() != AnonymousDisplayName {
		t.Fatalf("anonymous = %+v (%q)", anon, anon.DisplayName())
	}
	named := newContributor("42", "alice", 120)
	if named.Anonymous || named.DisplayName() != "alice" {
		t.Fatalf("named = %+v (%q)", named, named.DisplayName())
	}
	// No login from Twitch: no name is invented.
	if got := newContributor("43", "", 5).DisplayName(); got != "" {
		t.Fatalf("blank login display = %q, want empty", got)
	}
	// A consumer holding only the id (e.g. a payload without the flag) still
	// labels the anonymous row.
	if got := (Contributor{ChatterTwitchID: AnonymousChatterID}).DisplayName(); got != AnonymousDisplayName {
		t.Fatalf("id-only anonymous display = %q", got)
	}
}
