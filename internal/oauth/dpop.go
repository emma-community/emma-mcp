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
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Key is the DPoP key of one login: a P-256 key made at the login and kept
// with its refresh token. Two Keys of the same key are equal. String and
// GoString show its thumbprint only. The zero Key is no key: every Key
// that signs a proof comes from NewKey or ParseKey.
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

// proof is the DPoP proof of a request: method to u (its query and fragment
// left out, RFC 9449 section 4.2) at now, with the issuer's nonce when it
// gave one.
func (k Key) proof(method string, u *url.URL, nonce string, now time.Time) string {
	htu := *u
	htu.RawQuery, htu.Fragment, htu.RawFragment = "", "", ""
	claims := map[string]any{"jti": randomState(), "htm": method, "htu": htu.String(), "iat": now.Unix()}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	payload, _ := json.Marshal(claims) // strings and an int: Marshal never fails
	// An ES256 signer of a P-256 key: NewSigner and Sign never fail.
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k.private()},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	jws, _ := signer.Sign(payload)
	p, _ := jws.CompactSerialize() // one signature: CompactSerialize never fails
	return p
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

// dpopTransport adds a DPoP proof of its key to every request. When the
// issuer demands a nonce (RFC 9449 section 8), it sends the request once
// more, with a fresh proof carrying that nonce; a second demand, or a body
// that cannot be sent again, leaves the issuer's answer as it is.
type dpopTransport struct {
	base http.RoundTripper
	key  Key
}

func (t *dpopTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.send(req, "")
	if err != nil || req.GetBody == nil || !nonceDemanded(resp) {
		return resp, err
	}
	if body, err := req.GetBody(); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		retry := req.Clone(req.Context())
		retry.Body = body
		return t.send(retry, resp.Header.Get("DPoP-Nonce"))
	}
	return resp, nil // the body cannot be sent again: the issuer's answer stands
}

// send sends req with a new proof, carrying nonce when it is not "".
func (t *dpopTransport) send(req *http.Request, nonce string) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Header.Set("DPoP", t.key.proof(req.Method, req.URL, nonce, time.Now()))
	return t.base.RoundTrip(out)
}

// nonceDemanded reports whether the token endpoint's answer resp demands a
// DPoP nonce (RFC 9449 section 8): 400 with error use_dpop_nonce and a
// DPoP-Nonce header. The body of a 400 stays readable.
func nonceDemanded(resp *http.Response) bool {
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("DPoP-Nonce") == "" {
		return false
	}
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
