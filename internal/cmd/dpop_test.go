package cmd

import (
	"strings"
	"testing"

	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestLogin_DPoPKey is row 1: login keeps the key the issuer bound the
// sign-in to, and shows neither.
func TestLogin_DPoPKey(t *testing.T) {
	s := newStand(t)
	b := &browser{}
	if code := s.login(b); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	got, _ := s.store.get(s.test.Issuer)
	if got.Key.Thumbprint() == "" || s.iss.Local.BoundKey(got.RefreshToken) != got.Key.Thumbprint() {
		t.Errorf("stored %v, bound to it %v", got.Key, s.iss.Local.BoundKey(got.RefreshToken) == got.Key.Thumbprint())
	}
	s.noSecrets(b, got.RefreshToken, got.Key.Encode())
}

// TestLogin_RefreshOnly: a client policy that binds only the refresh token
// (a Bearer access token without cnf) is a valid login: login keeps the key
// the refresh token is bound to, and the stored sign-in logs out with it.
func TestLogin_RefreshOnly(t *testing.T) {
	s := newStand(t)
	s.iss.Local.Mode.Store(int32(testutil.RefreshOnly))
	b := &browser{}
	if code := s.login(b); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	got, _ := s.store.get(s.test.Issuer)
	if got.Key.Thumbprint() == "" || s.iss.Local.BoundKey(got.RefreshToken) != got.Key.Thumbprint() {
		t.Errorf("stored %v, bound to it %v", got.Key, s.iss.Local.BoundKey(got.RefreshToken) == got.Key.Thumbprint())
	}
	s.noSecrets(b, got.RefreshToken, got.Key.Encode())
	if code := s.app().Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
		t.Fatalf("logout exit %d: %s", code, s.stderr.String())
	}
	if s.iss.Local.Alive(got.SID) || s.iss.Local.LastProofKey() != got.Key.Thumbprint() || strings.Contains(s.stderr.String(), "could not revoke") {
		t.Errorf("session alive %v, stderr %q", s.iss.Local.Alive(got.SID), s.stderr.String())
	}
}

// TestLogin_NotBound is rows 3 and 5: an issuer that binds the refresh token
// to no key (it ignores DPoP) or to another key fails the login, names the
// client and the contour, stores nothing, and shows no secret. The sign-in
// the issuer gave is revoked with the login's key: with no binding the
// session ends; with another key the fake refuses the revocation, as it
// refuses every key but the bound one.
func TestLogin_NotBound(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    testutil.DPoPMode
		bindTo  string
		revokes int32
	}{
		{"issuer ignores DPoP", testutil.Unbound, "", 1},
		{"bound to another key", testutil.DPoPFull, oauth.NewKey().Thumbprint(), 0},
		{"refresh-only, bound to another key", testutil.RefreshOnly, oauth.NewKey().Thumbprint(), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStand(t)
			s.iss.Local.Mode.Store(int32(tc.mode))
			s.iss.Local.Shape(testutil.TokenShape{BindTo: tc.bindTo})
			b := &browser{}
			if code := s.login(b); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			want := "the issuer did not bind the refresh token to the login's DPoP key: client emma-mcp-local on test"
			if !strings.Contains(s.stderr.String(), want) {
				t.Errorf("stderr %q lacks %q", s.stderr.String(), want)
			}
			if _, ok := s.store.get(s.test.Issuer); ok || s.stdout.String() != "" || s.iss.Local.Revokes.Load() != tc.revokes ||
				strings.Contains(s.stderr.String(), "could not revoke the refused sign-in") != (tc.revokes == 0) {
				t.Errorf("stored %v, stdout %q, revokes %d, stderr %q", ok, s.stdout.String(), s.iss.Local.Revokes.Load(), s.stderr.String())
			}
			s.noSecrets(b)
		})
	}
}

// TestLogin_RefusedInSameSession: a refused login inside the SSO session of
// the stored sign-in is not revoked, which would end the stored one too.
func TestLogin_RefusedInSameSession(t *testing.T) {
	s := newStand(t)
	old := s.signIn()
	before, _ := s.store.get(s.test.Issuer)
	s.iss.Local.Mode.Store(int32(testutil.Unbound))
	s.iss.Local.Shape(testutil.TokenShape{SID: old})
	if code := s.login(&browser{}); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, s.stderr.String())
	}
	if got, _ := s.store.get(s.test.Issuer); got != before || !s.iss.Local.Alive(old) || s.iss.Local.Revokes.Load() != 0 {
		t.Errorf("stored sign-in kept %v, session alive %v, revokes %d", got == before, s.iss.Local.Alive(old), s.iss.Local.Revokes.Load())
	}
}

// TestLogin_RevokesWithOldKey is row 8: a new login revokes the previous
// sign-in with the previous sign-in's key, and logout with the stored key.
func TestLogin_RevokesWithOldKey(t *testing.T) {
	s := newStand(t)
	old := s.signIn()
	if code := s.login(&browser{}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	got, _ := s.store.get(s.test.Issuer)
	if s.iss.Local.Alive(old) || got.Key == testKey || s.iss.Local.LastProofKey() != testKey.Thumbprint() {
		t.Errorf("old session alive %v, new key is the old %v, last proof of the old key %v",
			s.iss.Local.Alive(old), got.Key == testKey, s.iss.Local.LastProofKey() == testKey.Thumbprint())
	}
	if code := s.app().Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
		t.Fatalf("logout exit %d: %s", code, s.stderr.String())
	}
	if s.iss.Local.Alive(got.SID) || s.iss.Local.LastProofKey() != got.Key.Thumbprint() || strings.Contains(s.stderr.String(), "could not revoke") {
		t.Errorf("session alive %v, stderr %q", s.iss.Local.Alive(got.SID), s.stderr.String())
	}
}
