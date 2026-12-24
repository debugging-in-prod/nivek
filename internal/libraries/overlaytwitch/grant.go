package overlaytwitch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Grant is a token pair as Twitch issued it at sign-in, in plaintext. Never
// log it.
type Grant struct {
	TwitchUserID string
	AccessToken  string
	RefreshToken string
	Scopes       []string
	ExpiresIn    time.Duration
}

// session is a user's opened token.
type session struct {
	userID       int
	twitchUserID string
	accessToken  string
	refreshToken string
	scopes       []string
	expiresAt    time.Time

	// sealedAccess is accessToken as stored: it identifies the row version.
	sealedAccess string
}

func (s *nivekOverlayTwitchServiceImpl) SaveGrant(ctx context.Context, userID int, g Grant) error {
	if g.TwitchUserID == "" || g.AccessToken == "" || g.RefreshToken == "" {
		return errors.New("save twitch grant: incomplete grant")
	}
	row, err := s.sealSession(session{
		userID:       userID,
		twitchUserID: g.TwitchUserID,
		accessToken:  g.AccessToken,
		refreshToken: g.RefreshToken,
		scopes:       g.Scopes,
		expiresAt:    s.now().UTC().Add(g.ExpiresIn),
	})
	if err != nil {
		return fmt.Errorf("save twitch grant: %w", err)
	}
	return s.store.Put(ctx, row)
}

func (s *nivekOverlayTwitchServiceImpl) sealSession(sess session) (StoredToken, error) {
	if s.sealer == nil {
		return StoredToken{}, errors.New("token sealing is not configured")
	}
	access, err := s.sealer.seal(sess.accessToken, sess.userID, "access")
	if err != nil {
		return StoredToken{}, err
	}
	refresh, err := s.sealer.seal(sess.refreshToken, sess.userID, "refresh")
	if err != nil {
		return StoredToken{}, err
	}
	return StoredToken{
		UserID:       sess.userID,
		TwitchUserID: sess.twitchUserID,
		AccessToken:  access,
		RefreshToken: refresh,
		Scopes:       strings.Join(sess.scopes, " "),
		ExpiresAt:    sess.expiresAt,
	}, nil
}

// load opens the stored token. No row (the broadcaster last signed in before
// tokens were stored) and an unreadable one both need a new sign-in.
func (s *nivekOverlayTwitchServiceImpl) load(ctx context.Context, userID int) (session, error) {
	if s.sealer == nil {
		return session{}, errors.New("token sealing is not configured")
	}
	row, found, err := s.store.Get(ctx, userID)
	if err != nil {
		return session{}, err
	}
	if !found {
		return session{}, reauthRequired(nil)
	}
	access, err := s.sealer.open(row.AccessToken, userID, "access")
	if err != nil {
		return session{}, reauthRequired(err)
	}
	refresh, err := s.sealer.open(row.RefreshToken, userID, "refresh")
	if err != nil {
		return session{}, reauthRequired(err)
	}
	return session{
		userID:       userID,
		twitchUserID: row.TwitchUserID,
		accessToken:  access,
		refreshToken: refresh,
		scopes:       strings.Fields(row.Scopes),
		expiresAt:    row.ExpiresAt,
		sealedAccess: row.AccessToken,
	}, nil
}

func (s *nivekOverlayTwitchServiceImpl) nearExpiry(sess session) bool {
	return !s.now().Add(refreshMargin).Before(sess.expiresAt)
}

// refresh replaces stale with a working token. One refresh per user runs at a
// time; whoever waited reuses the result instead of refreshing again.
func (s *nivekOverlayTwitchServiceImpl) refresh(ctx context.Context, stale session) (session, error) {
	unlock := s.locks.Lock(strconv.Itoa(stale.userID))
	defer unlock()
	if err := ctx.Err(); err != nil {
		return session{}, unavailable(err)
	}

	cur, err := s.load(ctx, stale.userID)
	if err != nil {
		return session{}, err
	}
	if cur.sealedAccess != stale.sealedAccess && !s.nearExpiry(cur) {
		return cur, nil
	}

	// Detached from the request: Twitch may rotate the refresh token, so a
	// caller hanging up between the exchange and the save must not lose it.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), httpTimeout+2*time.Second)
	defer cancel()

	tok, err := s.twitch.refresh(saveCtx, cur.refreshToken)
	if err != nil {
		if !errors.Is(err, errRefreshRejected) {
			return session{}, unavailable(err)
		}
		// A sign-in during the exchange may have replaced the dead token.
		if again, loadErr := s.load(saveCtx, cur.userID); loadErr == nil && again.sealedAccess != cur.sealedAccess {
			return again, nil
		}
		return session{}, reauthRequired(err)
	}

	next := cur
	next.accessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		next.refreshToken = tok.RefreshToken
	}
	if len(tok.Scope) > 0 {
		next.scopes = tok.Scope
	}
	next.expiresAt = s.now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second)

	row, err := s.sealSession(next)
	if err != nil {
		return session{}, fmt.Errorf("refresh twitch token for user %d: %w", cur.userID, err)
	}
	next.sealedAccess = row.AccessToken
	swapped, err := s.store.Swap(saveCtx, cur.sealedAccess, row)
	if err != nil {
		// The new token works for this call; the next one refreshes again.
		s.logger.Errorf("[OverlayTwitch] %v", err)
		return next, nil
	}
	if !swapped {
		// A sign-in stored a newer token meanwhile; keep that one.
		if again, loadErr := s.load(saveCtx, cur.userID); loadErr == nil {
			return again, nil
		}
	}
	return next, nil
}

// withToken runs call with the user's token, refreshing it first when it is
// about to expire and once more when Twitch rejects it anyway. A rejected
// call had no effect, so repeating it cannot send anything twice.
func (s *nivekOverlayTwitchServiceImpl) withToken(ctx context.Context, userID int, scope string, call func(session) error) error {
	sess, err := s.load(ctx, userID)
	if err != nil {
		return err
	}
	if scope != "" && !slices.Contains(sess.scopes, scope) {
		return missingScope(scope)
	}
	if s.nearExpiry(sess) {
		if sess, err = s.refresh(ctx, sess); err != nil {
			return err
		}
	}

	err = call(sess)
	if !isTokenRejected(err) {
		return translate(err, scope)
	}
	if sess, err = s.refresh(ctx, sess); err != nil {
		return err
	}
	if err = call(sess); isTokenRejected(err) {
		return reauthRequired(err)
	}
	return translate(err, scope)
}
