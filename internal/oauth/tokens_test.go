package oauth

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

func access(claims map[string]any) string { return testutil.Unsigned(claims) }

var fullClaims = map[string]any{"uid": "42", "email": "u@example.com", "companyGlobalId": "c-1"}

func without(name string) map[string]any {
	m := map[string]any{}
	for k, v := range fullClaims {
		if k != name {
			m[k] = v
		}
	}
	return m
}

func TestFromToken(t *testing.T) {
	exp := time.Now().Add(time.Minute)
	rt := testutil.Unsigned(map[string]any{"typ": "Offline", "sid": "s-1", "cnf": map[string]string{"jkt": "k-1"}})
	got := fromToken(&oauth2.Token{AccessToken: "at", RefreshToken: rt, Expiry: exp, TokenType: "Bearer"})
	want := Tokens{Access: "at", Refresh: rt, Expiry: exp, TokenType: "Bearer", RefreshTyp: "Offline", SID: "s-1", RefreshJKT: "k-1"}
	if got != want {
		t.Errorf("fromToken = %#v", got)
	}
	// An opaque refresh token has no claims.
	if got := fromToken(&oauth2.Token{RefreshToken: "opaque"}); got.SID != "" || got.RefreshTyp != "" {
		t.Errorf("opaque: %v", got)
	}
}

// TestTokens_BoundTo: the refresh token's cnf.jkt decides, whatever the
// access token's type; no jkt, a jkt of another key, or a refresh token
// that is not a JWT or has a cnf that is not an object with a string jkt is
// not bound; the zero Key is bound to nothing.
func TestTokens_BoundTo(t *testing.T) {
	key, other := NewKey(), NewKey()
	rt := func(cnf any) string {
		claims := map[string]any{"typ": "Offline", "sid": "s-1"}
		if cnf != nil {
			claims["cnf"] = cnf
		}
		return testutil.Unsigned(claims)
	}
	jkt := func(v any) any { return map[string]any{"jkt": v} }
	for _, tc := range []struct {
		name, tokenType, refresh string
		key                      Key
		want                     bool
	}{
		{"bound, Bearer access token", "Bearer", rt(jkt(key.Thumbprint())), key, true},
		{"bound, DPoP access token", "DPoP", rt(jkt(key.Thumbprint())), key, true},
		{"DPoP access token, refresh token without cnf", "DPoP", rt(nil), key, false},
		{"Bearer, refresh token without cnf", "Bearer", rt(nil), key, false},
		{"bound to another key", "DPoP", rt(jkt(other.Thumbprint())), key, false},
		{"cnf without jkt", "DPoP", rt(map[string]any{}), key, false},
		{"empty jkt", "DPoP", rt(jkt("")), key, false},
		{"jkt not a string", "DPoP", rt(jkt(1)), key, false},
		{"cnf not an object", "DPoP", rt("x"), key, false},
		{"refresh token not a JWT", "DPoP", "opaque", key, false},
		{"zero key against an empty jkt", "DPoP", rt(jkt("")), Key{}, false},
		{"zero key, refresh token without cnf", "DPoP", rt(nil), Key{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := fromToken(&oauth2.Token{AccessToken: "at", RefreshToken: tc.refresh, TokenType: tc.tokenType}).BoundTo(tc.key)
			if got != tc.want {
				t.Errorf("BoundTo = %v", got)
			}
		})
	}
}

// TestTokens_Redacted is AC11: printing Tokens shows no token.
func TestTokens_Redacted(t *testing.T) {
	tk := Tokens{Access: "access-secret", Refresh: "refresh-secret", SID: "s-1", TokenType: "Bearer"}
	for _, s := range []string{fmt.Sprint(tk), fmt.Sprintf("%v %+v %#v %s", tk, tk, tk, tk)} {
		noSecrets(t, s, tk.Access, tk.Refresh)
		if !strings.Contains(s, "s-1") {
			t.Errorf("%q lacks the sid", s)
		}
	}
}

func TestDecodeClaims(t *testing.T) {
	for _, tok := range []string{"", "a.b", "a.!!!.c", "a." + "bm90IGpzb24" + ".c"} {
		var id Identity
		decodeClaims(tok, &id)
		if id != (Identity{}) {
			t.Errorf("decodeClaims(%q) = %+v", tok, id)
		}
	}
	if id := (Tokens{Access: access(fullClaims)}).Identity(); id != (Identity{UID: "42", Email: "u@example.com", CompanyGlobalID: "c-1"}) {
		t.Errorf("Identity = %+v", id)
	}
}

// TestTokens_Usable is the login guard (AC3, C11): what a login refuses to
// keep.
func TestTokens_Usable(t *testing.T) {
	ok := Tokens{Access: access(fullClaims), Refresh: "rt", RefreshTyp: "Offline", SID: "s"}
	if err := ok.Usable(); err != nil {
		t.Fatalf("Usable: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Tokens)
		want string
	}{
		{"no refresh token", func(t *Tokens) { t.Refresh = "" }, "no refresh token"},
		{"online refresh token", func(t *Tokens) { t.RefreshTyp = "Refresh" }, `not an offline token (typ "Refresh")`},
		{"no sid", func(t *Tokens) { t.SID = "" }, "no session id"},
		{"no uid", func(t *Tokens) { t.Access = access(without("uid")) }, "no uid claim"},
		{"no email", func(t *Tokens) { t.Access = access(without("email")) }, "no email claim"},
		{"no company", func(t *Tokens) { t.Access = access(without("companyGlobalId")) }, "no companyGlobalId claim: your account is not fully set up"},
	} {
		tk := ok
		tc.edit(&tk)
		if err := tk.Usable(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
