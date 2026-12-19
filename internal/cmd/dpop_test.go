package cmd

import (
	"strings"
	"testing"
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

// TestLogin_NotDPoP is row 2: an issuer that answers Bearer tokens fails
// the login, names DPoP and the contour, stores nothing and revokes the
// sign-in it got, with the sign-in's key: the fake binds the refresh token
// to the key of the code exchange even then, and refuses a revocation with
// another key or none.
func TestLogin_NotDPoP(t *testing.T) {
	s := newStand(t)
	s.iss.Local.RequireDPoP.Store(false)
	b := &browser{}
	if code := s.login(b); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	want := `the issuer did not bind the login to a DPoP key (token_type "Bearer"): emma-mcp-local on test must require DPoP-bound tokens`
	if !strings.Contains(s.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", s.stderr.String(), want)
	}
	if _, ok := s.store.get(s.test.Issuer); ok || s.stdout.String() != "" || s.iss.Local.Revokes.Load() != 1 ||
		strings.Contains(s.stderr.String(), "could not revoke") {
		t.Errorf("stored %v, stdout %q, revokes %d, stderr %q", ok, s.stdout.String(), s.iss.Local.Revokes.Load(), s.stderr.String())
	}
	s.noSecrets(b)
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
