package oauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestKey_Encode: a key survives its stored form; two logins have two keys.
func TestKey_Encode(t *testing.T) {
	k := NewKey()
	got, err := ParseKey(k.Encode())
	if err != nil || got != k || got.Thumbprint() != k.Thumbprint() || k.Thumbprint() == "" {
		t.Errorf("ParseKey(Encode) = %v, %v; want %v", got, err, k)
	}
	if NewKey() == k {
		t.Error("NewKey made the same key twice")
	}
}

// TestParseKey_Errors is row 9: a stored key that is not base64url, not
// PKCS #8 or not P-256 is refused.
func TestParseKey_Errors(t *testing.T) {
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	pkcs8 := func(k any) string {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(der)
	}
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "the DPoP key is not a PKCS #8 key"},
		{"not base64url", "!!", "the DPoP key is not base64url"},
		{"padded", NewKey().Encode() + "=", "the DPoP key is not base64url"},
		{"not PKCS #8", "AAAA", "the DPoP key is not a PKCS #8 key"},
		{"P-384", pkcs8(p384), "the DPoP key is not a P-256 key"},
		{"Ed25519", pkcs8(ed), "the DPoP key is not a P-256 key"},
	} {
		if k, err := ParseKey(tc.in); err == nil || err.Error() != tc.want || k != (Key{}) {
			t.Errorf("%s: ParseKey = %v, %v; want %q", tc.name, k, err, tc.want)
		}
	}
}

// TestKey_Zero: the zero Key is no key.
func TestKey_Zero(t *testing.T) {
	var k Key
	if k.Encode() != "" || k.Thumbprint() != "" || k.String() != "no DPoP key" {
		t.Errorf("zero Key: %q %q %q", k.Encode(), k.Thumbprint(), k.String())
	}
}

// TestKey_Redacted is row 10: no verb prints the key, only its thumbprint.
func TestKey_Redacted(t *testing.T) {
	k := NewKey()
	holder := struct{ K Key }{k}
	out := fmt.Sprintf("%v %+v %#v %s %v %+v %#v", k, k, k, k, holder, holder, holder)
	raw, err := k.private().Bytes()
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{k.Encode(), base64.StdEncoding.EncodeToString([]byte(k.der)), k.der,
		base64.RawURLEncoding.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw), hex.EncodeToString(raw)} {
		if strings.Contains(out, secret) {
			t.Fatalf("the output shows the key (%d chars)", len(secret))
		}
	}
	if !strings.Contains(out, "DPoP key "+k.Thumbprint()) {
		t.Errorf("output %q lacks the thumbprint", out)
	}
}

// TestKey_Proof is rows 11 and 12: the proof is a dpop+jwt ES256 JWS whose
// embedded public key verifies it and has the key's thumbprint; htu has no
// query or fragment; each proof has its own jti.
func TestKey_Proof(t *testing.T) {
	k := NewKey()
	u, _ := url.Parse("https://id.example/realms/emma/protocol/openid-connect/token?x=1#frag")
	now := time.Unix(1_700_000_000, 0)
	jtis := map[string]bool{}
	for _, nonce := range []string{"", "n-1"} {
		p := k.proof(http.MethodPost, u, nonce, now)
		jws, err := jose.ParseSignedCompact(p, []jose.SignatureAlgorithm{jose.ES256})
		if err != nil || len(jws.Signatures) != 1 {
			t.Fatalf("ParseSigned: %v", err)
		}
		h := jws.Signatures[0].Protected
		jwk := h.JSONWebKey
		if h.Algorithm != "ES256" || h.ExtraHeaders[jose.HeaderType] != "dpop+jwt" || jwk == nil || !jwk.IsPublic() {
			t.Fatalf("header alg %q typ %v jwk %v", h.Algorithm, h.ExtraHeaders[jose.HeaderType], jwk)
		}
		sum, _ := jwk.Thumbprint(crypto.SHA256)
		if base64.RawURLEncoding.EncodeToString(sum) != k.Thumbprint() {
			t.Error("the embedded key is not the login's")
		}
		payload, err := jws.Verify(jwk)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		var c map[string]any
		if err := json.Unmarshal(payload, &c); err != nil {
			t.Fatal(err)
		}
		jti, _ := c["jti"].(string)
		if c["htm"] != "POST" || c["htu"] != "https://id.example/realms/emma/protocol/openid-connect/token" ||
			c["iat"] != float64(now.Unix()) || jti == "" || jtis[jti] {
			t.Errorf("claims %v", c)
		}
		jtis[jti] = true
		if got, _ := c["nonce"].(string); got != nonce {
			t.Errorf("nonce %q, want %q", got, nonce)
		}
		if _, has := c["nonce"]; nonce == "" && has {
			t.Error("a proof without a nonce has the claim")
		}
	}
}

// TestWithKey_Client: WithKey keeps the realm's client and its timeout,
// and the default client when the realm has none.
func TestWithKey_Client(t *testing.T) {
	if c := (Realm{}).WithKey(testKey).HTTP; c.Timeout != requestTimeout || c.Transport.(*dpopTransport).base != http.DefaultTransport {
		t.Errorf("no client: timeout %v, transport %T", c.Timeout, c.Transport)
	}
	own := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	c := Realm{HTTP: own}.WithKey(testKey).HTTP
	if c == own || c.Timeout != time.Second || c.Transport.(*dpopTransport).base != own.Transport || own.Transport == c.Transport {
		t.Errorf("own client: %v", c)
	}
}

// issuerStub answers each request with the next of its replies (the last
// repeats) and keeps the nonce, the jti and the body of each request.
type issuerStub struct {
	url     string
	client  *http.Client
	mu      sync.Mutex
	replies []func(http.ResponseWriter)
	nonces  []string
	jtis    []string
	bodies  []string
}

func newIssuerStub(t *testing.T, replies ...func(http.ResponseWriter)) *issuerStub {
	t.Helper()
	s := &issuerStub{replies: replies}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.url, s.client = srv.URL+"/token?q=1", Realm{HTTP: srv.Client()}.WithKey(testKey).HTTP
	return s
}

func (s *issuerStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	jws, err := jose.ParseSignedCompact(r.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	var c struct {
		Nonce string `json:"nonce"`
		JTI   string `json:"jti"`
	}
	if err == nil {
		_ = json.Unmarshal(jws.UnsafePayloadWithoutVerification(), &c)
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	n := len(s.nonces)
	s.nonces = append(s.nonces, c.Nonce)
	s.jtis = append(s.jtis, c.JTI)
	s.bodies = append(s.bodies, string(body))
	s.mu.Unlock()
	s.replies[min(n, len(s.replies)-1)](w)
}

// seen is the nonces, the jtis and the bodies of the requests so far.
func (s *issuerStub) seen() (nonces, jtis, bodies []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.nonces...), append([]string(nil), s.jtis...), append([]string(nil), s.bodies...)
}

// post sends the form "a=b" and returns the status and body of the answer;
// edit changes the request first.
func (s *issuerStub) post(t *testing.T, edit func(*http.Request)) (int, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, s.url, strings.NewReader("a=b"))
	if edit != nil {
		edit(req)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// reply answers status with body and the headers h (name, value pairs).
func reply(status int, body string, h ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(h); i += 2 {
			w.Header().Set(h[i], h[i+1])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const useNonce = `{"error":"use_dpop_nonce"}`

// TestDPoPTransport_Nonce is rows 5 to 7: a nonce demand of the token
// endpoint (400 use_dpop_nonce with a DPoP-Nonce header) is answered once,
// with a fresh proof carrying the nonce and the same body; a second demand
// and any other answer stand, their body readable; a body that cannot be
// sent again is not sent again.
func TestDPoPTransport_Nonce(t *testing.T) {
	ok := reply(http.StatusOK, "fine")
	demand := reply(http.StatusBadRequest, useNonce, "DPoP-Nonce", "n-1")
	noBody := func(r *http.Request) {
		r.Body, r.GetBody = io.NopCloser(struct{ io.Reader }{strings.NewReader("a=b")}), nil
	}
	for _, tc := range []struct {
		name    string
		replies []func(http.ResponseWriter)
		edit    func(*http.Request)
		status  int
		body    string
		nonces  []string // of the requests sent
	}{
		{name: "use_dpop_nonce", replies: []func(http.ResponseWriter){demand, ok},
			status: 200, body: "fine", nonces: []string{"", "n-1"}},
		{name: "a second demand stands", replies: []func(http.ResponseWriter){demand, reply(http.StatusBadRequest, useNonce, "DPoP-Nonce", "n-2")},
			status: 400, body: useNonce, nonces: []string{"", "n-1"}},
		{name: "no GetBody", replies: []func(http.ResponseWriter){demand, ok}, edit: noBody,
			status: 400, body: useNonce, nonces: []string{""}},
		{name: "GetBody fails", replies: []func(http.ResponseWriter){demand, ok},
			edit:   func(r *http.Request) { r.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("gone") } },
			status: 400, body: useNonce, nonces: []string{""}},
		{name: "invalid_grant with a nonce", replies: []func(http.ResponseWriter){reply(http.StatusBadRequest, `{"error":"invalid_grant"}`, "DPoP-Nonce", "n-1")},
			status: 400, body: `{"error":"invalid_grant"}`, nonces: []string{""}},
		{name: "400 not JSON", replies: []func(http.ResponseWriter){reply(http.StatusBadRequest, "oops", "DPoP-Nonce", "n-1")},
			status: 400, body: "oops", nonces: []string{""}},
		{name: "use_dpop_nonce without a nonce", replies: []func(http.ResponseWriter){reply(http.StatusBadRequest, useNonce)},
			status: 400, body: useNonce, nonces: []string{""}},
		{name: "401 with a nonce", replies: []func(http.ResponseWriter){
			reply(http.StatusUnauthorized, useNonce, "WWW-Authenticate", `DPoP error="use_dpop_nonce"`, "DPoP-Nonce", "n-1")},
			status: 401, body: useNonce, nonces: []string{""}},
		{name: "500 with a nonce", replies: []func(http.ResponseWriter){reply(http.StatusInternalServerError, useNonce, "DPoP-Nonce", "n-1")},
			status: 500, body: useNonce, nonces: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIssuerStub(t, tc.replies...)
			status, body := s.post(t, tc.edit)
			nonces, jtis, bodies := s.seen()
			if status != tc.status || body != tc.body || strings.Join(nonces, ",") != strings.Join(tc.nonces, ",") {
				t.Errorf("answer %d %q, nonces %q; want %d %q, %q", status, body, nonces, tc.status, tc.body, tc.nonces)
			}
			for i, b := range bodies {
				if b != "a=b" || jtis[i] == "" || slices.Contains(jtis[:i], jtis[i]) {
					t.Errorf("request %d: body %q, jtis %q", i, b, jtis)
				}
			}
		})
	}
}

// TestDPoPTransport_NonceNotKept: a nonce an answer gave is not sent with
// the next request, whether the retry was accepted (with a new nonce in the
// answer) or demanded once more; the transport keeps no state between
// requests.
func TestDPoPTransport_NonceNotKept(t *testing.T) {
	demand := func(n string) func(http.ResponseWriter) {
		return reply(http.StatusBadRequest, useNonce, "DPoP-Nonce", n)
	}
	okNext := reply(http.StatusOK, "fine", "DPoP-Nonce", "n-2")
	for _, tc := range []struct {
		name    string
		replies []func(http.ResponseWriter)
	}{
		{name: "retry accepted, answer names a new nonce", replies: []func(http.ResponseWriter){demand("n-1"), okNext}},
		{name: "retry demanded again", replies: []func(http.ResponseWriter){demand("n-1"), demand("n-2"), okNext}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIssuerStub(t, tc.replies...)
			s.post(t, nil)
			s.post(t, nil)
			if nonces, _, _ := s.seen(); strings.Join(nonces, ",") != ",n-1," {
				t.Errorf("nonces %q; want [\"\" \"n-1\" \"\"]", nonces)
			}
		})
	}
}

// TestDPoPTransport_Unreachable: a request the issuer never gets returns
// the transport's error.
func TestDPoPTransport_Unreachable(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, down.URL, strings.NewReader("a=b"))
	resp, err := (Realm{}).WithKey(testKey).HTTP.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Errorf("Do: %v", err)
	}
}

// TestLogin_DPoP is row 1: the login's tokens are DPoP tokens bound to the
// login's key.
func TestLogin_DPoP(t *testing.T) {
	iss := testutil.NewIssuer(t)
	b := newBrowser(t)
	got, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: b.open, Out: io.Discard, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !got.DPoPBound() || iss.Local.BoundKey(got.Refresh) != testKey.Thumbprint() {
		t.Errorf("token_type %q, bound to the login's key %v", got.TokenType, iss.Local.BoundKey(got.Refresh) == testKey.Thumbprint())
	}
}

// TestRefresh_DPoP is rows 3 to 5 against the fake issuer: the login's key
// refreshes, also after a nonce demand; another key is invalid_grant, as
// Keycloak 26 answers it, and so is a login inside the same SSO session
// with another key, which leaves the older refresh token bound to its own
// key.
func TestRefresh_DPoP(t *testing.T) {
	iss := testutil.NewIssuer(t)
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	iss.Local.NonceOnce.Store(true)
	got, err := testRealm(iss).Refresh(context.Background(), rt)
	if err != nil || got.SID != sid || !got.DPoPBound() || iss.Local.NonceDemands.Load() != 1 {
		t.Fatalf("Refresh = %v, %v; nonce demands %d", got, err, iss.Local.NonceDemands.Load())
	}
	otherKey := NewKey()
	other := Realm{Contour: Contour{Name: "test", Issuer: iss.URL(), PortalURL: testPortal}, HTTP: iss.Client()}.WithKey(otherKey)
	const mismatch = "DPoP confirmation doesn't match DPoP proof"
	if _, err := other.Refresh(context.Background(), got.Refresh); !errors.Is(err, ErrInvalidGrant) || !strings.Contains(err.Error(), mismatch) {
		t.Errorf("another key: %v, want invalid_grant %q", err, mismatch)
	}
	if !iss.Local.Alive(sid) {
		t.Error("the refused refresh ended the session")
	}
	got, err = testRealm(iss).Refresh(context.Background(), got.Refresh)
	if err != nil {
		t.Fatalf("the login's key after the refused refresh: %v", err)
	}
	iss.Local.Shape(testutil.TokenShape{SID: sid})
	relogin, err := other.Login(context.Background(), LoginOptions{Open: newBrowser(t).open, Out: io.Discard, Timeout: 10 * time.Second})
	if err != nil || relogin.SID != sid || iss.Local.BoundKey(relogin.Refresh) != otherKey.Thumbprint() {
		t.Fatalf("SSO re-login = %v, %v; bound to its key %v", relogin, err, iss.Local.BoundKey(relogin.Refresh) == otherKey.Thumbprint())
	}
	if _, err := other.Refresh(context.Background(), got.Refresh); !errors.Is(err, ErrInvalidGrant) || !strings.Contains(err.Error(), mismatch) {
		t.Errorf("the older refresh token with the re-login's key: %v, want invalid_grant %q", err, mismatch)
	}
	if _, err := testRealm(iss).Refresh(context.Background(), got.Refresh); err != nil {
		t.Errorf("the older refresh token with its own key after the SSO re-login: %v", err)
	}
}

// TestTokens_DPoPBound: token_type is case-insensitive (RFC 9449 section 5).
func TestTokens_DPoPBound(t *testing.T) {
	for typ, want := range map[string]bool{"DPoP": true, "dpop": true, "Bearer": false, "": false} {
		if got := (Tokens{TokenType: typ}).DPoPBound(); got != want {
			t.Errorf("DPoPBound(%q) = %v", typ, got)
		}
	}
}
