package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
)

// expiryMargin is how long before its expiry an access token is renewed:
// a token must still be valid when the gateway checks it.
const expiryMargin = 30 * time.Second

// refreshBudget bounds one renewal: reading the store, the refresh grant
// and saving the new refresh token.
const refreshBudget = 10 * time.Second

// UserTokens is the emma.TokenSource of local mode: the access tokens of
// the user signed in to one issuer with `emma-mcp login`. The access token
// lives in memory until 30 s before it expires; then one renewal, shared by
// every caller, reads the stored [Session], refreshes it and stores the new
// refresh token. Reading the store on every renewal is what lets a later
// login or logout take effect without a restart.
//
// The session is identified by its sid (L11): the new refresh token is
// saved only over the entry of the same sid (last write wins: another
// process on the same login may have refreshed too). Another sid (a new
// login) is adopted and refreshed instead, no entry (a logout) is "not
// signed in"; nothing is written then.
type UserTokens struct {
	realm oauth.Realm
	store Store
	warn  io.Writer
	now   func() time.Time

	mu       sync.Mutex
	current  oauth.Tokens
	inflight *flight[oauth.Tokens]
}

// NewUserTokens returns the token source of the login to realm kept in
// store; warn gets the notes of a renewal that worked but could not save
// its refresh token (stderr).
func NewUserTokens(realm oauth.Realm, store Store, warn io.Writer) *UserTokens {
	return &UserTokens{realm: realm, store: store, warn: warn, now: time.Now}
}

// Token returns an access token that is valid for at least 30 s.
func (u *UserTokens) Token(ctx context.Context) (string, error) {
	u.mu.Lock()
	if u.current.Access != "" && u.now().Before(u.current.Expiry.Add(-expiryMargin)) {
		access := u.current.Access
		u.mu.Unlock()
		return access, nil
	}
	if u.inflight == nil {
		u.inflight = startFlight(ctx, u.renew)
	}
	f := u.inflight
	u.mu.Unlock()
	t, err := f.wait(ctx)
	if err != nil {
		return "", err
	}
	return t.Access, nil
}

// Invalidate drops token when it is the current access token: the gateway
// refused it, so the next call renews it.
func (u *UserTokens) Invalidate(token string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.current.Access == token {
		u.current = oauth.Tokens{}
	}
}

// renew is the shared renewal: it refreshes the stored session and keeps
// the access token it got.
func (u *UserTokens) renew(ctx context.Context) (oauth.Tokens, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	t, err := u.refresh(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.inflight = nil
	if err == nil {
		u.current = t
	}
	return t, err
}

// refresh refreshes the stored session, adopting a new login at most once.
func (u *UserTokens) refresh(ctx context.Context) (oauth.Tokens, error) {
	s, err := u.store.Load(u.issuer())
	if err != nil {
		return oauth.Tokens{}, u.loadError(err)
	}
	t, adopted, err := u.refreshSession(ctx, s)
	if adopted == nil {
		return t, err
	}
	t, adopted, err = u.refreshSession(ctx, *adopted)
	if adopted == nil {
		return t, err
	}
	return oauth.Tokens{}, &errclass.AuthError{Err: errors.New("the stored login changed twice while refreshing: call again")}
}

// refreshSession refreshes s with its DPoP key and saves the new refresh
// token, bound to the same key, over the entry of s only. When the refresh
// fails or the entry no longer holds s, the entry is read again: it returns
// the stored session when the entry now holds another login, to refresh
// that one.
func (u *UserTokens) refreshSession(ctx context.Context, s Session) (oauth.Tokens, *Session, error) {
	t, err := u.realm.WithKey(s.Key).Refresh(ctx, s.RefreshToken)
	if err == nil {
		err = u.store.SaveIfSession(u.issuer(), Session{RefreshToken: t.Refresh, SID: s.SID, Key: s.Key})
		if err == nil {
			return t, nil, nil
		}
		if !errors.Is(err, ErrNotSignedIn) && !errors.Is(err, ErrOtherLogin) {
			u.note("refreshed the login but could not save it: %v", err)
			return t, nil, nil
		}
	}
	stored, loadErr := u.store.Load(u.issuer())
	switch {
	case errors.Is(loadErr, ErrNotSignedIn):
		return oauth.Tokens{}, nil, u.notSignedIn()
	case loadErr == nil && stored.SID != s.SID:
		return oauth.Tokens{}, &stored, nil
	case errors.Is(err, oauth.ErrInvalidGrant):
		return oauth.Tokens{}, nil, &errclass.AuthError{Err: fmt.Errorf(
			"session expired or revoked: run `emma-mcp login --contour %s`", u.realm.Contour.Name)}
	case errors.Is(err, ErrNotSignedIn), errors.Is(err, ErrOtherLogin):
		// The entry changed during the save and cannot be read now.
		return oauth.Tokens{}, nil, &errclass.AuthError{Err: errors.New("the stored login changed while refreshing: call again")}
	}
	return oauth.Tokens{}, nil, err
}

// loadError is the error of a call whose stored session cannot be read.
func (u *UserTokens) loadError(err error) error {
	if errors.Is(err, ErrNotSignedIn) {
		return u.notSignedIn()
	}
	return &errclass.AuthError{Err: StoreHint(err, u.realm.Contour.Name)}
}

// notSignedIn is the error of a call with no stored login.
func (u *UserTokens) notSignedIn() error {
	return &errclass.AuthError{Err: fmt.Errorf(
		"not signed in to %s: run `emma-mcp login --contour %s`, or set EMMA_CLIENT_ID and EMMA_CLIENT_SECRET for service-app mode",
		u.issuer(), u.realm.Contour.Name)}
}

// note writes one line to the warning writer.
func (u *UserTokens) note(format string, args ...any) {
	_, _ = fmt.Fprintf(u.warn, "emma-mcp: "+format+"\n", args...)
}

func (u *UserTokens) issuer() string { return u.realm.Contour.Issuer }
