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
	rt := testutil.Unsigned(map[string]any{"typ": "Offline", "sid": "s-1"})
	got := fromToken(&oauth2.Token{AccessToken: "at", RefreshToken: rt, Expiry: exp, TokenType: "Bearer"})
	want := Tokens{Access: "at", Refresh: rt, Expiry: exp, TokenType: "Bearer", RefreshTyp: "Offline", SID: "s-1"}
	if got != want {
		t.Errorf("fromToken = %#v", got)
	}
	// An opaque refresh token has no claims.
	if got := fromToken(&oauth2.Token{RefreshToken: "opaque"}); got.SID != "" || got.RefreshTyp != "" {
		t.Errorf("opaque: %v", got)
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
