package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// twoSessions leaves the stand with two live sign-ins of contour "test": a
// keychain entry (login 1) and, written while the keychain was out of reach
// (login 2), a file entry that Load returns instead of it. It returns the
// App on the default store, the sign-in file and the sids of the file and
// of the keychain entry.
func (s *stand) twoSessions() (a *App, path, fileSID, keychainSID string) {
	s.t.Helper()
	a, path = s.defaultStore()
	a.Open = (&browser{}).open
	a.LoginTimeout = 10 * time.Second
	login := func() {
		s.t.Helper()
		if code := a.Run(s.t.Context(), []string{"login", "--contour", "test"}); code != 0 {
			s.t.Fatalf("login: exit %d: %s", code, s.stderr.String())
		}
	}
	login()
	b, _ := s.store.get(s.test.Issuer)
	keychainSID = b.SID

	none := keychainErr("the keychain refused: no D-Bus")
	s.store.loadErr, s.store.saveErr, s.store.deleteErr = none, none, none
	login()
	s.store.loadErr, s.store.saveErr, s.store.deleteErr = nil, nil, nil

	raw, err := os.ReadFile(path) //nolint:gosec // the sign-in file of the test
	var stored struct {
		SID string `json:"sid"`
	}
	if err != nil || json.Unmarshal(raw, &stored) != nil {
		s.t.Fatalf("no sign-in file: %v", err)
	}
	fileSID = stored.SID
	if fileSID == keychainSID || !s.iss.Local.Alive(fileSID) || !s.iss.Local.Alive(keychainSID) {
		s.t.Fatalf("setup: file %q alive %v, keychain %q alive %v", fileSID, s.iss.Local.Alive(fileSID), keychainSID, s.iss.Local.Alive(keychainSID))
	}
	if r := s.iss.Local.Revokes.Load(); r != 0 {
		s.t.Fatalf("setup revoked %d sessions", r)
	}
	return a, path, fileSID, keychainSID
}

// TestLogout_RevokesEverySession: a file entry that hides a keychain entry
// (the keychain was out of reach at the login that wrote it) does not keep
// the keychain sign-in live after a logout.
func TestLogout_RevokesEverySession(t *testing.T) {
	s := newStand(t)
	a, path, fileSID, keychainSID := s.twoSessions()
	if code := a.Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if s.iss.Local.Alive(fileSID) || s.iss.Local.Alive(keychainSID) || s.iss.Local.Revokes.Load() != 2 {
		t.Errorf("file alive %v, keychain alive %v, revokes %d", s.iss.Local.Alive(fileSID), s.iss.Local.Alive(keychainSID), s.iss.Local.Revokes.Load())
	}
	if _, ok := s.store.get(s.test.Issuer); ok {
		t.Error("the keychain entry is still stored")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("sign-in file: %v", err)
	}
}

// TestLogin_RevokesEverySession: a login on a desktop that also holds a
// file entry revokes it and the keychain entry it overwrites.
func TestLogin_RevokesEverySession(t *testing.T) {
	s := newStand(t)
	a, _, fileSID, keychainSID := s.twoSessions()
	if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	now, ok := s.store.get(s.test.Issuer)
	if !ok || now.SID == keychainSID || now.SID == fileSID || !s.iss.Local.Alive(now.SID) {
		t.Fatalf("new login %q (stored %v) alive %v", now.SID, ok, s.iss.Local.Alive(now.SID))
	}
	if s.iss.Local.Alive(fileSID) || s.iss.Local.Alive(keychainSID) || s.iss.Local.Revokes.Load() != 2 {
		t.Errorf("file alive %v, keychain alive %v, revokes %d", s.iss.Local.Alive(fileSID), s.iss.Local.Alive(keychainSID), s.iss.Local.Revokes.Load())
	}
}

// TestLogout_UnreadableFileKeychainSession: a file entry that cannot be
// read does not hide the keychain sign-in from a logout, which removes both
// and revokes the one it can read; a login revokes it too.
func TestLogout_UnreadableFileKeychainSession(t *testing.T) {
	for _, cmd := range []string{"logout", "login"} {
		t.Run(cmd, func(t *testing.T) {
			s := newStand(t)
			a, path := s.defaultStore()
			a.Open = (&browser{}).open
			a.LoginTimeout = 10 * time.Second
			if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 0 {
				t.Fatalf("login: exit %d: %s", code, s.stderr.String())
			}
			b, _ := s.store.get(s.test.Issuer)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.store().Load(s.test.Issuer); !errors.Is(err, auth.ErrUnreadable) {
				t.Fatalf("setup: Load answers %v", err)
			}
			if code := a.Run(t.Context(), []string{cmd, "--contour", "test"}); code != 0 {
				t.Fatalf("%s: exit %d: %s", cmd, code, s.stderr.String())
			}
			if s.iss.Local.Alive(b.SID) || s.iss.Local.Revokes.Load() != 1 {
				t.Errorf("keychain sign-in alive %v, revokes %d", s.iss.Local.Alive(b.SID), s.iss.Local.Revokes.Load())
			}
			if _, err := os.Stat(path); cmd == "logout" && !os.IsNotExist(err) {
				t.Errorf("sign-in file: %v", err)
			}
		})
	}
}

// TestLogin_SameSessionNotRevoked: a login inside the SSO session of the
// stored one (the same sid, a new refresh token) replaces the stored
// sign-in and revokes nothing: revoking the old refresh token would end the
// session the new one belongs to.
func TestLogin_SameSessionNotRevoked(t *testing.T) {
	s := newStand(t)
	a, _ := s.defaultStore()
	a.Open = (&browser{}).open
	a.LoginTimeout = 10 * time.Second
	login := func() {
		t.Helper()
		if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 0 {
			t.Fatalf("login: exit %d: %s", code, s.stderr.String())
		}
	}
	login()
	first, ok := s.store.get(s.test.Issuer)
	if !ok {
		t.Fatal("no first sign-in")
	}
	s.iss.Local.Shape(testutil.TokenShape{SID: first.SID})
	login()
	now, ok := s.store.get(s.test.Issuer)
	if !ok || now.SID != first.SID || now.RefreshToken == first.RefreshToken {
		t.Errorf("stored %q (stored %v), want sid %q with a new refresh token", now.SID, ok, first.SID)
	}
	if !s.iss.Local.Alive(first.SID) || s.iss.Local.Revokes.Load() != 0 {
		t.Errorf("session alive %v, revokes %d", s.iss.Local.Alive(first.SID), s.iss.Local.Revokes.Load())
	}
}
