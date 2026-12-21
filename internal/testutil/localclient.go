package testutil

// The public client emma-mcp-local of the fake issuer (local mode): the
// authorization endpoint, the code grant with PKCE S256, the refresh grant
// and revocation, as Keycloak 26 answers them with
// revoke_refresh_token=false: a session keeps its sid across refreshes,
// every refresh rotates the refresh token, an older refresh token of a live
// session stays valid, and revoking a refresh token ends its session only.
//
// In the modes DPoPFull (the default, the client with
// dpop.bound.access.tokens=true) and RefreshOnly every grant and revocation
// needs a valid DPoP proof (RFC 9449). Each refresh token is bound to the
// key (jkt) of the proof of the grant that issued it, as Keycloak puts
// cnf.jkt in the refresh token: a login inside an SSO session (same sid)
// leaves the older refresh tokens bound to their keys. A refresh with a
// proof of another key is invalid_grant, as Keycloak 26 answers. Keycloak's
// revocation endpoint checks no binding; the fake does, so that a test sees
// which key a revocation used.

import (
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
)

// LocalClientID is the client id of the local client.
const LocalClientID = "emma-mcp-local"

// LocalClient is the fake's client emma-mcp-local. Its knobs are set
// before the requests they shape.
type LocalClient struct {
	// CodeGrants, Refreshes and Revokes count the grants that issued tokens
	// and the revocations that ended a session.
	CodeGrants, Refreshes, Revokes atomic.Int32
	// TokenStatus and TokenError, when TokenStatus is not 0, are the answer
	// of every code and refresh grant.
	TokenStatus atomic.Int32
	TokenError  atomic.Value // string
	// RevokeStatus, when not 0, is the answer of every revocation.
	RevokeStatus atomic.Int32
	// RevokeHang makes every revocation wait, unanswered, until the caller
	// gives up.
	RevokeHang atomic.Bool
	// Deny, when set, is the error the authorization endpoint redirects
	// with instead of a code.
	Deny atomic.Value // string
	// Mode is how the issuer treats DPoP; a [DPoPMode], DPoPFull by default.
	Mode atomic.Int32
	// NonceOnce makes the next DPoP request without the issuer's nonce
	// answer 400 use_dpop_nonce with a DPoP-Nonce header; the nonce is then
	// required.
	NonceOnce atomic.Bool
	// NonceDemands counts the use_dpop_nonce answers.
	NonceDemands atomic.Int32

	i *Issuer

	mu       sync.Mutex
	shape    TokenShape
	uid      string
	codes    map[string]pendingCode
	refresh  map[string]grant // refresh token → its session and key
	alive    map[string]bool  // sid → session not ended
	jtis     map[string]bool  // jti of the proofs seen
	nonce    string           // the nonce demanded, "" before
	lastJKT  string           // jkt of the last proof accepted
	issued   map[string]bool  // access tokens
	lastAuth url.Values
}

// DPoPMode is how the fake issuer treats DPoP.
type DPoPMode int32

const (
	// DPoPFull demands a proof, binds both tokens to its key and answers
	// token_type DPoP: the client with dpop.bound.access.tokens=true.
	DPoPFull DPoPMode = iota
	// RefreshOnly demands a proof and binds the refresh token to its key,
	// but answers a Bearer access token without cnf: Keycloak's client
	// policy that binds only refresh tokens.
	RefreshOnly
	// Unbound ignores DPoP: no proof is needed, the tokens are Bearer and
	// carry no cnf.
	Unbound
)

// TokenShape bends the tokens of the next grants, to test the login guard.
type TokenShape struct {
	// NoRefresh leaves the refresh token out of the answer.
	NoRefresh bool
	// RefreshTyp is the refresh token's typ; empty is Offline.
	RefreshTyp string
	// NoSID leaves sid out of the refresh token.
	NoSID bool
	// SID is the session the next code grants join: a login inside the SSO
	// session of an earlier one, which keeps its sid. Empty is a new session.
	SID string
	// BindTo is the thumbprint of the key the next grants bind their tokens
	// to, instead of the key of the proof. Empty is the proof's key.
	BindTo string
	// Omit leaves this claim out of the access token: uid, email or
	// companyGlobalId.
	Omit string
}

type pendingCode struct {
	challenge, redirect string
}

// grant is what a refresh token is bound to: its session and the
// thumbprint of the key of the proof of the grant that issued it.
type grant struct {
	sid, jkt string
}

func (l *LocalClient) init(i *Issuer) {
	l.i = i
	l.uid = UserUID
	l.codes, l.refresh, l.alive, l.issued = map[string]pendingCode{}, map[string]grant{}, map[string]bool{}, map[string]bool{}
	l.jtis = map[string]bool{}
}

// Shape sets the shape of the tokens of the next grants.
func (l *LocalClient) Shape(s TokenShape) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.shape = s
}

// SetUser sets the uid of the access tokens of the next grants (another
// user signing in).
func (l *LocalClient) SetUser(uid string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.uid = uid
}

// LastAuthorize is the query of the last request to the authorization
// endpoint.
func (l *LocalClient) LastAuthorize() url.Values {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastAuth
}

// Issued reports whether token is an access token of the local client:
// the gateway's Accept.
func (l *LocalClient) Issued(token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.issued[token]
}

// Alive reports whether the session sid has not ended.
func (l *LocalClient) Alive(sid string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.alive[sid]
}

// ExpireSessions ends every session, as an idle timeout would.
func (l *LocalClient) ExpireSessions() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for sid := range l.alive {
		l.alive[sid] = false
	}
}

// NewSession starts a session as a sign-in with the DPoP key of thumbprint
// jkt would, without the browser, and returns its refresh token, bound to
// that key, and sid.
func (l *LocalClient) NewSession(jkt string) (refreshToken, sid string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sid = uuid.NewString()
	l.alive[sid] = true
	return l.refreshToken(grant{sid, jkt}, "Offline"), sid
}

// BoundKey is the thumbprint of the key refreshToken is bound to.
func (l *LocalClient) BoundKey(refreshToken string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refresh[refreshToken].jkt
}

// LastProofKey is the thumbprint of the key of the last DPoP proof the
// fake accepted.
func (l *LocalClient) LastProofKey() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastJKT
}

// authorize answers the authorization endpoint: it checks the request a
// login sends and redirects to its redirect URI with a code (the user
// signed in at once) or with the Deny error.
func (l *LocalClient) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	l.mu.Lock()
	l.lastAuth = q
	l.mu.Unlock()
	redirect := q.Get("redirect_uri")
	switch {
	case q.Get("client_id") != LocalClientID,
		q.Get("response_type") != "code",
		q.Get("code_challenge_method") != "S256",
		q.Get("code_challenge") == "",
		q.Get("state") == "",
		!strings.HasPrefix(redirect, "http://127.0.0.1:"),
		!strings.Contains(" "+q.Get("scope")+" ", " offline_access "):
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	back := url.Values{"state": {q.Get("state")}}
	if deny, _ := l.Deny.Load().(string); deny != "" {
		back.Set("error", deny)
		back.Set("error_description", "the user said no")
	} else {
		code := randomToken()
		l.mu.Lock()
		l.codes[code] = pendingCode{challenge: q.Get("code_challenge"), redirect: redirect}
		l.mu.Unlock()
		back.Set("code", code)
	}
	http.Redirect(w, r, redirect+"?"+back.Encode(), http.StatusFound) //nolint:gosec // a loopback redirect, checked above
}

// token answers the code and refresh grants of the local client.
func (l *LocalClient) token(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	if f.Get("client_id") != LocalClientID {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client", "error_description": "Invalid client"})
		return
	}
	if s := l.TokenStatus.Load(); s != 0 {
		code, _ := l.TokenError.Load().(string)
		writeJSON(w, int(s), map[string]any{"error": code, "error_description": "refused by the test"})
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	jkt, ok := l.checkProof(w, r)
	if !ok {
		return
	}
	var sid string
	switch f.Get("grant_type") {
	case "authorization_code":
		pc, ok := l.codes[f.Get("code")]
		delete(l.codes, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || pc.redirect != f.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != pc.challenge {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "Code not valid"})
			return
		}
		sid = l.shape.SID
		if sid == "" {
			sid = uuid.NewString()
		}
		l.alive[sid] = true
		l.CodeGrants.Add(1)
	default:
		g := l.refresh[f.Get("refresh_token")]
		sid = g.sid
		if !l.alive[sid] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "Session not active"})
			return
		}
		if g.jkt != jkt {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": keyMismatch})
			return
		}
		l.Refreshes.Add(1)
	}
	if l.shape.BindTo != "" {
		jkt = l.shape.BindTo
	}
	writeJSON(w, http.StatusOK, l.answer(grant{sid, jkt})) //nolint:gosec // a fake token answer
}

// keyMismatch is Keycloak 26's error_description of a refresh token used
// with a proof of another key.
const keyMismatch = "DPoP confirmation doesn't match DPoP proof"

// answer is the token answer of the grant g, shaped by the knobs. l.mu is
// held.
func (l *LocalClient) answer(g grant) map[string]any {
	sid := g.sid
	now := time.Now()
	claims := map[string]any{
		"iss": l.i.URL(), "sub": "user-sub", "azp": LocalClientID, "typ": "Bearer", "sid": sid,
		"iat": now.Unix(), "exp": now.Add(l.i.Lifetime).Unix(),
		"companyGlobalId": l.i.Company.String(), "uid": l.uid, "email": UserEmail, "jti": uuid.NewString(),
	}
	tokenType := "Bearer"
	if l.mode() == DPoPFull {
		tokenType = "DPoP"
		claims["cnf"] = map[string]string{"jkt": g.jkt}
	}
	delete(claims, l.shape.Omit)
	access := l.i.sign(l.i.key, claims)
	l.issued[access] = true
	out := map[string]any{"access_token": access, "expires_in": int(l.i.Lifetime.Seconds()), "token_type": tokenType,
		"scope": "openid offline_access email profile"}
	if !l.shape.NoRefresh {
		typ := l.shape.RefreshTyp
		if typ == "" {
			typ = "Offline"
		}
		out["refresh_token"] = l.refreshToken(g, typ)
	}
	return out
}

// refreshToken issues a refresh token of the grant g. l.mu is held.
func (l *LocalClient) refreshToken(g grant, typ string) string {
	claims := map[string]any{"typ": typ, "sid": g.sid, "jti": uuid.NewString(), "azp": LocalClientID}
	if g.jkt != "" {
		claims["cnf"] = map[string]string{"jkt": g.jkt}
	}
	if l.shape.NoSID {
		delete(claims, "sid")
	}
	tok := Unsigned(claims)
	l.refresh[tok] = g
	return tok
}

// revoke answers the revocation endpoint: a refresh token of the local
// client ends its session.
func (l *LocalClient) revoke(w http.ResponseWriter, r *http.Request) {
	if l.RevokeHang.Load() {
		_, _ = io.Copy(io.Discard, r.Body) // so the server sees the caller hang up
		<-r.Context().Done()
		return
	}
	if s := l.RevokeStatus.Load(); s != 0 {
		writeJSON(w, int(s), map[string]any{"error": "server_error"})
		return
	}
	_ = r.ParseForm()
	if r.PostForm.Get("client_id") != LocalClientID || r.PostForm.Get("token_type_hint") != "refresh_token" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	jkt, ok := l.checkProof(w, r)
	if !ok {
		return
	}
	g, known := l.refresh[r.PostForm.Get("token")]
	if known && g.jkt != jkt {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": keyMismatch})
		return
	}
	if known && l.alive[g.sid] {
		l.alive[g.sid] = false
		l.Revokes.Add(1)
	}
	w.WriteHeader(http.StatusOK)
}

// mode is the DPoPMode.
func (l *LocalClient) mode() DPoPMode { return DPoPMode(l.Mode.Load()) }

// checkProof checks the DPoP proof of r and returns its key's thumbprint.
// When the proof is missing or wrong it answers r (400 invalid_request as
// Keycloak, or use_dpop_nonce) and returns false; an Unbound issuer looks at
// no proof and knows no key (""). l.mu is held.
func (l *LocalClient) checkProof(w http.ResponseWriter, r *http.Request) (string, bool) {
	if l.mode() == Unbound {
		return "", true
	}
	c, jkt, err := l.verifyProof(r)
	switch {
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": err.Error()})
		return "", false
	case l.NonceOnce.Load() && (l.nonce == "" || c.Nonce != l.nonce):
		if l.nonce == "" {
			l.nonce = randomToken()
		}
		l.NonceDemands.Add(1)
		w.Header().Set("DPoP-Nonce", l.nonce)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "use_dpop_nonce", "error_description": "Authorization server requires nonce in DPoP proof"})
		return "", false
	}
	l.jtis[c.JTI] = true
	l.lastJKT = jkt
	return jkt, true
}

// proofClaims are the claims of a DPoP proof.
type proofClaims struct {
	JTI   string `json:"jti"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	IAT   int64  `json:"iat"`
	Nonce string `json:"nonce"`
}

// verifyProof verifies the DPoP proof of r (RFC 9449 section 4.3): one
// ES256 JWS of type dpop+jwt, signed by the JWK in its header, for r's
// method and URL, issued within a minute, not seen before. It returns its
// claims and its key's thumbprint. l.mu is held.
func (l *LocalClient) verifyProof(r *http.Request) (proofClaims, string, error) {
	var c proofClaims
	values := r.Header.Values("DPoP")
	if len(values) != 1 {
		return c, "", errors.New("DPoP proof is missing")
	}
	jws, err := jose.ParseSignedCompact(values[0], []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(jws.Signatures) != 1 {
		return c, "", errors.New("DPoP proof is not an ES256 JWS")
	}
	h := jws.Signatures[0].Protected
	if h.ExtraHeaders[jose.HeaderType] != "dpop+jwt" || h.JSONWebKey == nil || !h.JSONWebKey.IsPublic() {
		return c, "", errors.New("DPoP proof has no type dpop+jwt or no public jwk")
	}
	payload, err := jws.Verify(h.JSONWebKey)
	if err != nil {
		return c, "", errors.New("DPoP proof signature does not verify")
	}
	if json.Unmarshal(payload, &c) != nil {
		return c, "", errors.New("DPoP proof claims unreadable")
	}
	now := time.Now()
	switch {
	case c.HTM != r.Method || c.HTU != "http://"+r.Host+r.URL.Path:
		return c, "", errors.New("DPoP proof is for another request")
	case c.IAT < now.Add(-time.Minute).Unix() || c.IAT > now.Add(time.Minute).Unix():
		return c, "", errors.New("DPoP proof iat out of range")
	case c.JTI == "" || l.jtis[c.JTI]:
		return c, "", errors.New("DPoP proof replayed")
	}
	sum, _ := h.JSONWebKey.Thumbprint(crypto.SHA256)
	return c, base64.RawURLEncoding.EncodeToString(sum), nil
}

// randomToken is a random opaque value.
func randomToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
