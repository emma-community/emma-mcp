package auth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// RFC 8693 token exchange parameters.
//
//nolint:gosec // grant and token type URNs, not credentials
const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeAccess    = "urn:ietf:params:oauth:token-type:access_token"
)

// Exchange cache tuning.
const (
	// exchangeSkew is how long before its expiry an exchanged token is
	// exchanged again, as the SDK renews a service-app token.
	exchangeSkew = 30 * time.Second
	// defaultCacheSize bounds the exchanged tokens kept, one per signed-in
	// user token.
	defaultCacheSize = 1024
	// exchangeTimeout bounds one exchange call.
	exchangeTimeout = 10 * time.Second
)

// Exchanger trades a signed-in user's access token for a platform token by
// Keycloak standard token exchange (RFC 8693), as the confidential client
// emma-mcp-server. The platform token is the same user's, issued
// to that client, so it carries the claims the gateway reads
// (companyGlobalId, uid, email) and no projectGlobalId.
//
// Exchanged tokens are cached per user token until shortly before they
// expire. The cache is keyed by a SHA-256 of the user token, never the token
// itself, and holds at most a bounded number of entries. Safe for concurrent
// use.
type Exchanger struct {
	tokenURL     string
	clientID     string
	clientSecret string
	http         *http.Client
	now          func() time.Time
	max          int

	mu    sync.Mutex
	cache map[[sha256.Size]byte]exchanged
}

// exchanged is one cached platform token.
type exchanged struct {
	token  string
	expiry time.Time
}

// NewExchanger returns an [Exchanger] that posts to tokenURL (the issuer's
// token endpoint) as clientID with clientSecret. hc, when not nil, carries
// the calls.
func NewExchanger(tokenURL, clientID, clientSecret string, hc *http.Client) *Exchanger {
	if hc == nil {
		hc = &http.Client{Timeout: exchangeTimeout}
	}
	return &Exchanger{tokenURL: tokenURL, clientID: clientID, clientSecret: clientSecret, http: hc,
		now: time.Now, max: defaultCacheSize, cache: map[[sha256.Size]byte]exchanged{}}
}

// Token returns the platform token of the user token subject, from the cache
// or a fresh exchange. A refusal is an [errclass.AuthError]; a token
// endpoint that does not answer, or answers 5xx, is an error that wrote
// nothing. No error carries either token.
func (x *Exchanger) Token(ctx context.Context, subject string) (string, error) {
	key := sha256.Sum256([]byte(subject))
	now := x.now()
	x.mu.Lock()
	if e, ok := x.cache[key]; ok && now.Before(e.expiry.Add(-exchangeSkew)) {
		x.mu.Unlock()
		return e.token, nil
	}
	x.mu.Unlock()
	e, err := x.exchange(ctx, subject)
	if err != nil {
		return "", err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.evict(now)
	x.cache[key] = e
	return e.token, nil
}

// Invalidate drops the cached platform token of subject when it is token:
// the platform refused it, so the next call exchanges again.
func (x *Exchanger) Invalidate(subject, token string) {
	key := sha256.Sum256([]byte(subject))
	x.mu.Lock()
	defer x.mu.Unlock()
	if e, ok := x.cache[key]; ok && e.token == token {
		delete(x.cache, key)
	}
}

// evict makes room for one entry: it drops the expired ones, then, while the
// cache is still full, the one that expires first. x.mu is held.
func (x *Exchanger) evict(now time.Time) {
	if len(x.cache) < x.max {
		return
	}
	for k, e := range x.cache {
		if !now.Before(e.expiry) {
			delete(x.cache, k)
		}
	}
	for len(x.cache) >= x.max {
		var first [sha256.Size]byte
		var at time.Time
		for k, e := range x.cache {
			if at.IsZero() || e.expiry.Before(at) {
				first, at = k, e.expiry
			}
		}
		delete(x.cache, first)
	}
}

// exchange asks the token endpoint for a platform token: same user, no
// other audience, an access token.
func (x *Exchanger) exchange(ctx context.Context, subject string) (exchanged, error) {
	form := url.Values{
		"grant_type":           {grantTokenExchange},
		"subject_token":        {subject},
		"subject_token_type":   {tokenTypeAccess},
		"requested_token_type": {tokenTypeAccess},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return exchanged{}, fmt.Errorf("token exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(x.clientID), url.QueryEscape(x.clientSecret))
	resp, err := x.http.Do(req)
	if err != nil {
		// A *url.Error: no answer, nothing written.
		return exchanged{}, fmt.Errorf("token exchange: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return exchanged{}, fmt.Errorf("token exchange: reading the answer: %w",
			&url.Error{Op: "Post", URL: x.tokenURL, Err: err})
	}
	if resp.StatusCode >= 500 {
		return exchanged{}, fmt.Errorf("token exchange: %w",
			&url.Error{Op: "Post", URL: x.tokenURL, Err: fmt.Errorf("HTTP %d", resp.StatusCode)})
	}
	if resp.StatusCode != http.StatusOK {
		return exchanged{}, &errclass.AuthError{Err: fmt.Errorf("token exchange refused: HTTP %d%s",
			resp.StatusCode, oauthError(body))}
	}
	var ok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(body, &ok) != nil || ok.AccessToken == "" {
		return exchanged{}, &errclass.AuthError{Err: errors.New("token exchange: the answer carries no access_token")}
	}
	life := time.Duration(ok.ExpiresIn) * time.Second
	if life <= 0 {
		life = time.Minute
	}
	return exchanged{token: ok.AccessToken, expiry: x.now().Add(life)}, nil
}

// oauthError is ": <error> (<error_description>)" of an OAuth error answer,
// or "" when body is none. Only those two fields are read: an error answer
// never echoes the subject token in them.
func oauthError(body []byte) string {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error == "" {
		return ""
	}
	out := ": " + truncate(e.Error, 64)
	if e.Description != "" {
		out += " (" + truncate(e.Description, 200) + ")"
	}
	return out
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Source returns the SDK token source of the user token subject.
func (x *Exchanger) Source(subject string) emma.TokenSource {
	return exchangedSource{x: x, subject: subject}
}

// exchangedSource is the [emma.TokenSource] of one signed-in user token.
type exchangedSource struct {
	x       *Exchanger
	subject string
}

func (s exchangedSource) Token(ctx context.Context) (string, error) { return s.x.Token(ctx, s.subject) }
func (s exchangedSource) Invalidate(token string)                   { s.x.Invalidate(s.subject, token) }
