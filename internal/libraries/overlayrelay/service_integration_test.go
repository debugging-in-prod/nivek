//go:build integration

// Runs the overlay relay's ingest + replay SQL against a real Postgres with
// database/init.sql and database/overlay-relay.sql applied: the CI
// "db-migrations" job. Uses the same POSTGRES_* env vars and connection path as
// core-api.
//
//	go test -tags integration ./internal/libraries/overlayrelay/ -run Integration
package overlayrelay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/conman"
	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// pgOnlyNivek is a NivekService that only provides Postgres and a logger. Any
// other method panics via the nil embedded interface.
type pgOnlyNivek struct {
	nivek.NivekService
	pg     conman.PostgresConnectionManager
	logger *logrus.Logger
}

func (p pgOnlyNivek) Postgres() conman.PostgresConnectionManager { return p.pg }
func (p pgOnlyNivek) Logger() *logrus.Logger                     { return p.logger }

func TestIntegrationSlotsEventIngestAndReplay(t *testing.T) {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	opts := *nivek.GetStartupConnectionsForPostgres()[conman.DefaultConnection]
	mgr := conman.NewPostgresConnectionManager(logger)
	t.Cleanup(func() { _ = mgr.Close() })
	sess, err := mgr.NewConnection(conman.DefaultConnection, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()

	tag := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
	twitchID, login := "95"+tag, "it_overlay_"+tag
	if _, err := sess.SQL().ExecContext(ctx,
		`INSERT INTO nivek.users (twitch_id, twitch_login, twitch_display_name) VALUES ($1, $2, $2)`, twitchID, login); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// overlay_event rows cascade with the user.
		_, _ = sess.SQL().ExecContext(ctx, `DELETE FROM nivek.users WHERE twitch_id = $1`, twitchID)
	})

	svc := NewService(pgOnlyNivek{pg: mgr, logger: logger})

	payload, _ := json.Marshal(SlotsPayload{SpinID: "abc", UserID: "42", UserLogin: "alice", UserName: "Alice",
		Result: "win", Symbols: []string{"seven", "seven", "seven"}, Bet: 10, Payout: 200, NewBalance: 290,
		UnitName: "coins", CreatedAt: "2026-12-05T12:00:00Z"})
	in := Incoming{
		TwitchMessageID:   SlotsMessageIDPrefix + "0123456789abcdef0123456789abcdef",
		BroadcasterUserID: twitchID,
		Kind:              KindSlots,
		Payload:           payload,
	}

	first, isNew, err := svc.Ingest(in)
	if err != nil || !isNew || first.Seq != 1 || first.Kind != KindSlots {
		t.Fatalf("first ingest = %+v isNew=%v err=%v", first, isNew, err)
	}
	// Same spin again: deduped by (user_id, twitch_message_id).
	again, isNew, err := svc.Ingest(in)
	if err != nil || isNew || again.Seq != 0 {
		t.Fatalf("repeat ingest = %+v isNew=%v err=%v, want isNew=false", again, isNew, err)
	}

	// Replay passes kind 'slots' through (it filters only legacy 'command').
	events, err := svc.EventsAfter(first.UserId, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != KindSlots || events[0].TwitchMessageId != in.TwitchMessageID {
		t.Fatalf("replay = %+v", events)
	}
	var got SlotsPayload
	if err := json.Unmarshal(events[0].Payload, &got); err != nil || got.Result != "win" || len(got.Symbols) != 3 || got.NewBalance != 290 {
		t.Fatalf("replayed payload = %+v (%v)", got, err)
	}
}
