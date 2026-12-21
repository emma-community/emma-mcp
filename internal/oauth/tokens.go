package oauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// Tokens are the answer of a code exchange or a refresh. String and
// GoString leave the tokens out, so that no log or error shows them.
type Tokens struct {
	Access    string
	Refresh   string
	Expiry    time.Time
	TokenType string
	// RefreshTyp is the refresh token's typ claim: Offline for an offline
	// session, the only kind a login keeps.
	RefreshTyp string
	// SID is the refresh token's sid claim: the Keycloak session, which
	// identifies a login (PLAN L11).
	SID string
	// RefreshJKT is the refresh token's cnf.jkt claim: the thumbprint of the
	// DPoP key the issuer bound it to; empty when it is not bound.
	RefreshJKT string
}

// String describes t without its tokens.
func (t Tokens) String() string {
	return fmt.Sprintf("oauth.Tokens{TokenType: %q, Expiry: %s, RefreshTyp: %q, SID: %q}",
		t.TokenType, t.Expiry.Format(time.RFC3339), t.RefreshTyp, t.SID)
}

// GoString is String, for %#v.
func (t Tokens) GoString() string { return t.String() }

// fromToken reads the claims a login needs from t's refresh token.
func fromToken(t *oauth2.Token) Tokens {
	var rc struct {
		Typ string `json:"typ"`
		SID string `json:"sid"`
		Cnf struct {
			JKT string `json:"jkt"`
		} `json:"cnf"`
	}
	decodeClaims(t.RefreshToken, &rc)
	return Tokens{Access: t.AccessToken, Refresh: t.RefreshToken, Expiry: t.Expiry, TokenType: t.TokenType,
		RefreshTyp: rc.Typ, SID: rc.SID, RefreshJKT: rc.Cnf.JKT}
}

// BoundTo reports whether the issuer bound t's refresh token to k (its
// cnf.jkt is k's thumbprint, RFC 9449 section 6). The access token's type
// does not matter: a client policy may leave it a Bearer token.
func (t Tokens) BoundTo(k Key) bool { return t.RefreshJKT != "" && t.RefreshJKT == k.Thumbprint() }

// Identity is who an access token acts as: the claims the emma API reads.
type Identity struct {
	UID             string `json:"uid"`
	Email           string `json:"email"`
	CompanyGlobalID string `json:"companyGlobalId"`
}

// Identity reads the claims of t's access token; a claim it cannot read is
// empty.
func (t Tokens) Identity() Identity {
	var id Identity
	decodeClaims(t.Access, &id)
	return id
}

// Usable says why t cannot be kept as a login, or nil: a login needs an
// offline refresh token of a session (sid) and an access token with the
// claims the emma API reads.
func (t Tokens) Usable() error {
	id := t.Identity()
	switch {
	case t.Refresh == "":
		return errors.New("the issuer answered no refresh token: the client " + ClientID + " must allow offline_access")
	case t.RefreshTyp != "Offline":
		return fmt.Errorf("the refresh token is not an offline token (typ %q): the client %s must grant offline_access", t.RefreshTyp, ClientID)
	case t.SID == "":
		return errors.New("the refresh token carries no session id (sid)")
	case id.UID == "":
		return missingClaim("uid")
	case id.Email == "":
		return missingClaim("email")
	case id.CompanyGlobalID == "":
		return missingClaim("companyGlobalId")
	}
	return nil
}

func missingClaim(name string) error {
	return fmt.Errorf("the access token carries no %s claim: your account is not fully set up in emma "+
		"(sign in to the emma portal once, or ask your company's admin)", name)
}

// decodeClaims decodes the payload of the JWT token into v WITHOUT
// verifying it; v keeps its zero fields when token is not a JWT.
func decodeClaims(token string, v any) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return
	}
	_ = json.Unmarshal(payload, v)
}
