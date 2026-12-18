package testutil

// A fake of the portal's Keycloak realm for remote mode: OIDC
// discovery, a JWKS with one generated RSA key, and a token endpoint that
// does standard token exchange (RFC 8693) for the confidential client
// emma-mcp-server. Mint issues the user access tokens an MCP client would
// hold after signing in as emma-mcp.

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Credentials of the exchange client the fake issuer accepts.
const (
	ExchangeClientID     = "emma-mcp-server"
	ExchangeClientSecret = "exchange-secret" //nolint:gosec // a fake credential of the fake issuer
)

// Fake user claims of the exchanged tokens.
const (
	UserUID   = "4242"
	UserEmail = "user@example.com"
)

// Issuer is a fake OIDC issuer on an httptest server.
type Issuer struct {
	// Company is the companyGlobalId of the exchanged tokens.
	Company uuid.UUID
	// ExchangeStatus, when not 0, is the status every exchange answers,
	// with an OAuth error body.
	ExchangeStatus atomic.Int32
	// Exchanges counts the exchange calls that issued a token.
	Exchanges atomic.Int32
	// Lifetime is the expires_in of the exchanged tokens (default 300 s).
	Lifetime time.Duration

	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey

	mu        sync.Mutex
	users     map[string]bool // user tokens minted
	exchanged map[string]bool // platform tokens issued

	// Local is the public client emma-mcp-local of local mode
	// (localclient.go).
	Local LocalClient
}

// NewIssuer starts a fake issuer, closed when the test ends.
func NewIssuer(t *testing.T) *Issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &Issuer{Company: uuid.New(), Lifetime: 300 * time.Second, t: t, key: key,
		users: map[string]bool{}, exchanged: map[string]bool{}}
	i.Local.init(i)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /realms/emma/.well-known/openid-configuration", i.discovery)
	mux.HandleFunc("GET /realms/emma/protocol/openid-connect/certs", i.jwks)
	mux.HandleFunc("POST /realms/emma/protocol/openid-connect/token", i.token)
	mux.HandleFunc("GET /realms/emma/protocol/openid-connect/auth", i.Local.authorize)
	mux.HandleFunc("POST /realms/emma/protocol/openid-connect/revoke", i.Local.revoke)
	i.srv = httptest.NewServer(i.noDPoP(mux))
	t.Cleanup(i.srv.Close)
	return i
}

// noDPoP fails the test when a request to the issuer carries a DPoP proof
// header, and refuses that request: emma-mcp sends no DPoP proof, in local
// mode as in remote mode (Bearer tokens only).
func (i *Issuer) noDPoP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, sent := r.Header["Dpop"]; sent {
			i.t.Errorf("%s %s carries a DPoP header: emma-mcp must send no DPoP proof", r.Method, r.URL.Path)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "unexpected DPoP proof"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// URL is the issuer URL, the realm's.
func (i *Issuer) URL() string { return i.srv.URL + "/realms/emma" }

// Client is an HTTP client of the fake issuer.
func (i *Issuer) Client() *http.Client { return i.srv.Client() }

func (i *Issuer) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                i.URL(),
		"authorization_endpoint":                i.URL() + "/protocol/openid-connect/auth",
		"token_endpoint":                        i.URL() + "/protocol/openid-connect/token",
		"jwks_uri":                              i.URL() + "/protocol/openid-connect/certs",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:token-exchange"},
	})
}

func (i *Issuer) jwks(w http.ResponseWriter, _ *http.Request) {
	pub := i.key.PublicKey
	enc := base64.RawURLEncoding.EncodeToString
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1",
		"n": enc(pub.N.Bytes()), "e": enc(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

// token answers a token exchange: client emma-mcp-server by basic auth, a
// subject token minted by Mint, an access token asked for. The code and
// refresh grants are the local client's.
func (i *Issuer) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if g := r.PostForm.Get("grant_type"); g == "authorization_code" || g == "refresh_token" {
		i.Local.token(w, r)
		return
	}
	if r.Header.Get("DPoP") != "" {
		// Remote mode sends no DPoP proof: its tokens are not bound to a key.
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "unexpected DPoP proof"})
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok || id != ExchangeClientID || secret != ExchangeClientSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized_client", "error_description": "Invalid client credentials"})
		return
	}
	if s := i.ExchangeStatus.Load(); s != 0 {
		writeJSON(w, int(s), map[string]any{"error": "invalid_request", "error_description": "exchange refused"})
		return
	}
	_ = r.ParseForm()
	subject := r.PostForm.Get("subject_token")
	i.mu.Lock()
	known := i.users[subject]
	i.mu.Unlock()
	switch {
	case r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange",
		r.PostForm.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:access_token",
		r.PostForm.Get("requested_token_type") != "urn:ietf:params:oauth:token-type:access_token",
		r.PostForm.Get("audience") != "":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	case !known:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_token", "error_description": "Invalid token"})
		return
	}
	now := time.Now()
	tok := i.sign(i.key, map[string]any{
		"iss": i.URL(), "sub": "user-sub", "azp": ExchangeClientID, "typ": "Bearer",
		"aud": []string{"account"}, "iat": now.Unix(), "exp": now.Add(i.Lifetime).Unix(),
		"companyGlobalId": i.Company.String(), "uid": UserUID, "email": UserEmail,
	})
	i.mu.Lock()
	i.exchanged[tok] = true
	i.mu.Unlock()
	i.Exchanges.Add(1)
	writeJSON(w, http.StatusOK, map[string]any{ //nolint:gosec // a fake token answer
		"access_token": tok, "expires_in": int(i.Lifetime.Seconds()), "token_type": "Bearer",
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

// Exchanged reports whether token is a platform token this issuer
// exchanged: the gateway's Accept.
func (i *Issuer) Exchanged(token string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.exchanged[token]
}

// UserToken describes a user access token to mint.
type UserToken struct {
	// Audience is aud; Scope the space-separated scope claim.
	Audience []string
	Scope    string
	// Expiry is exp; zero is an hour from now. NotBefore, when set, is nbf.
	Expiry, NotBefore time.Time
	// Issuer is iss; empty is the issuer's own URL.
	Issuer string
	// ForeignKey signs with a key the JWKS does not hold.
	ForeignKey bool
}

// Mint returns a signed user access token as described.
func (i *Issuer) Mint(t *testing.T, u UserToken) string {
	t.Helper()
	if u.Expiry.IsZero() {
		u.Expiry = time.Now().Add(time.Hour)
	}
	if u.Issuer == "" {
		u.Issuer = i.URL()
	}
	claims := map[string]any{
		"iss": u.Issuer, "sub": "user-sub", "aud": u.Audience, "scope": u.Scope, "azp": "emma-mcp",
		"typ": "Bearer", "iat": time.Now().Unix(), "exp": u.Expiry.Unix(), "email": UserEmail,
	}
	if !u.NotBefore.IsZero() {
		claims["nbf"] = u.NotBefore.Unix()
	}
	key := i.key
	if u.ForeignKey {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			t.Fatal(err)
		}
	}
	tok := i.sign(key, claims)
	i.mu.Lock()
	i.users[tok] = true
	i.mu.Unlock()
	return tok
}

// sign returns the RS256 JWT of claims under key, kid k1.
func (i *Issuer) sign(key *rsa.PrivateKey, claims map[string]any) string {
	enc := base64.RawURLEncoding.EncodeToString
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	payload, _ := json.Marshal(claims)
	input := enc(header) + "." + enc(payload)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return input + "." + enc(sig)
}

// Unsigned returns a JWT with claims and no signature (alg none), as the
// fake gateway's own tokens are.
func Unsigned(claims map[string]any) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(claims)
	return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(payload) + "." + strings.Repeat("x", 3)
}
