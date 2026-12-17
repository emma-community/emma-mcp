package oauth

// DPoP (RFC 9449): every request to the issuer of a login carries a proof
// signed by the login's own key, and the issuer binds the refresh token to
// that key. A refresh token taken without its key is of no use.

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Key is the DPoP key of one login: a P-256 key made at the login and kept
// with its refresh token. Two Keys of the same key are equal. String and
// GoString show its thumbprint only. The zero Key is no key: it signs no
// proof.
type Key struct {
	der string // PKCS #8 of a P-256 private key
}

// NewKey makes the key of a new login.
func NewKey() Key {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader) // crypto/rand never fails
	der, _ := x509.MarshalPKCS8PrivateKey(priv)                // a P-256 key always encodes
	return Key{der: string(der)}
}

// private is k's private key; nil for the zero Key.
func (k Key) private() *ecdsa.PrivateKey {
	if k.der == "" {
		return nil
	}
	priv, _ := x509.ParsePKCS8PrivateKey([]byte(k.der)) // NewKey and ParseKey keep P-256 keys only
	return priv.(*ecdsa.PrivateKey)
}

// ParseKey reads a key [Key.Encode] wrote.
func ParseKey(s string) (Key, error) {
	der, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Key{}, errors.New("the DPoP key is not base64url")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return Key{}, errors.New("the DPoP key is not a PKCS #8 key")
	}
	if priv, ok := parsed.(*ecdsa.PrivateKey); !ok || priv.Curve != elliptic.P256() {
		return Key{}, errors.New("the DPoP key is not a P-256 key")
	}
	return Key{der: string(der)}, nil
}

// Encode is the stored form of k: base64url of its PKCS #8 encoding; ""
// for the zero Key.
func (k Key) Encode() string { return base64.RawURLEncoding.EncodeToString([]byte(k.der)) }

// Thumbprint is the JWK thumbprint of k's public key (RFC 7638, SHA-256,
// base64url): the jkt the issuer binds the tokens to; "" for the zero Key.
func (k Key) Thumbprint() string {
	priv := k.private()
	if priv == nil {
		return ""
	}
	sum, _ := (&jose.JSONWebKey{Key: &priv.PublicKey}).Thumbprint(crypto.SHA256) // a P-256 public key always has one
	return base64.RawURLEncoding.EncodeToString(sum)
}

// String shows the key's thumbprint, never the key.
func (k Key) String() string {
	if k.der == "" {
		return "no DPoP key"
	}
	return "DPoP key " + k.Thumbprint()
}

// GoString is String, for %#v.
func (k Key) GoString() string { return k.String() }

// errNoKey is the error of a proof without a key.
var errNoKey = errors.New("no DPoP key: run `emma-mcp login`")

// proof is the DPoP proof of a request: method to u (its query and fragment
// left out, RFC 9449 section 4.2) at now, with the issuer's nonce when it
// gave one.
func (k Key) proof(method string, u *url.URL, nonce string, now time.Time) (string, error) {
	priv := k.private()
	if priv == nil {
		return "", errNoKey
	}
	htu := *u
	htu.RawQuery, htu.Fragment, htu.RawFragment = "", "", ""
	claims := map[string]any{"jti": randomState(), "htm": method, "htu": htu.String(), "iat": now.Unix()}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	payload, _ := json.Marshal(claims) // strings and an int: Marshal never fails
	// An ES256 signer of a P-256 key: NewSigner and Sign never fail.
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: priv},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	jws, _ := signer.Sign(payload)
	return jws.CompactSerialize()
}

// WithKey returns r whose requests to the issuer carry DPoP proofs of k.
// The HTTP client is r's, its timeout included.
func (r Realm) WithKey(k Key) Realm {
	c := *r.client()
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = &dpopTransport{base: base, key: k}
	r.HTTP = &c
	return r
}

// dpopTransport adds the DPoP proof of its key to every request. When the
// issuer demands a nonce (use_dpop_nonce), it sends the request again,
// once, with the nonce; it keeps the last nonce the issuer gave for the
// next request.
type dpopTransport struct {
	base http.RoundTripper
	key  Key

	mu    sync.Mutex
	nonce string
}

func (t *dpopTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.send(req)
	if err != nil {
		return nil, err
	}
	if !nonceDemanded(resp) || req.GetBody == nil {
		return resp, nil
	}
	if body, err := req.GetBody(); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		retry := req.Clone(req.Context())
		retry.Body = body
		return t.send(retry)
	}
	return resp, nil // the body cannot be sent again: the issuer's answer stands
}

// send sends req with a proof under the last nonce and keeps the nonce of
// the answer.
func (t *dpopTransport) send(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	nonce := t.nonce
	t.mu.Unlock()
	p, err := t.key.proof(req.Method, req.URL, nonce, time.Now())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Header.Set("DPoP", p)
	resp, err := t.base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	if n := resp.Header.Get("DPoP-Nonce"); n != "" {
		t.mu.Lock()
		t.nonce = n
		t.mu.Unlock()
	}
	return resp, nil
}

// nonceDemanded reports whether resp demands a DPoP nonce (RFC 9449
// sections 8 and 9): 400 with error use_dpop_nonce from the token endpoint,
// 401 with that error in WWW-Authenticate from a resource, and a DPoP-Nonce
// header either way. The body of a 400 stays readable.
func nonceDemanded(resp *http.Response) bool {
	if resp.Header.Get("DPoP-Nonce") == "" {
		return false
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return strings.Contains(resp.Header.Get("WWW-Authenticate"), `error="use_dpop_nonce"`)
	case http.StatusBadRequest:
		head, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
		var e struct {
			Error string `json:"error"`
		}
		return json.Unmarshal(head, &e) == nil && e.Error == "use_dpop_nonce"
	}
	return false
}
