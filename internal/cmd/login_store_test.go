package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestLogin_NoKeychain is R25 and AC5: on a machine with no keychain
// (headless Linux, WSL, a container, CI) the default store keeps the
// sign-in in a 0600 file of the user config directory with one warning per
// process; stdio uses it; logout removes it, and a second logout says
// "Not signed in".
func TestLogin_NoKeychain(t *testing.T) {
	keyring.MockInitWithError(errors.New("org.freedesktop.DBus.Error.ServiceUnknown: The name org.freedesktop.secrets was not provided by any .service files"))
	t.Cleanup(keyring.MockInit)
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, home)
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	s := newStand(t)
	sum := sha256.Sum256([]byte(s.test.Issuer))
	dir := filepath.Join(cfg, "emma-mcp", "logins")
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".json")

	b := &browser{}
	a := s.app()
	a.Store = nil
	a.Open = b.open
	a.LoginTimeout = 10 * time.Second
	for range 2 {
		if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 0 {
			t.Fatalf("login: exit %d: %s", code, s.stderr.String())
		}
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the sign-in file of the test
	if err != nil {
		t.Fatalf("no sign-in file: %v", err)
	}
	var stored struct {
		SID          string `json:"sid"`
		RefreshToken string `json:"refresh_token"`
		Issuer       string `json:"issuer"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || stored.Issuer != s.test.Issuer || !s.iss.Local.Alive(stored.SID) {
		t.Fatalf("file: %v, issuer %q", err, stored.Issuer)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		di, _ := os.Stat(dir)
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Errorf("modes: file %v, directory %v", fi.Mode().Perm(), di.Mode().Perm())
		}
	}
	warning := "emma-mcp: the system keychain is not available (the keychain refused: org.freedesktop.DBus.Error.ServiceUnknown: " +
		"The name org.freedesktop.secrets was not provided by any .service files): the sign-in is stored unencrypted in " +
		path + ", readable only by your user\n"
	if strings.Count(s.stderr.String(), warning) != 1 || strings.Count(s.stderr.String(), "keychain") != strings.Count(warning, "keychain") {
		t.Errorf("stderr %q, want the warning once", s.stderr.String())
	}
	if want := "Signed in as " + testutil.UserEmail + " (" + s.test.Issuer + ")\n"; s.stdout.String() != want+want {
		t.Errorf("stdout %q", s.stdout.String())
	}
	if s.iss.Local.Revokes.Load() != 1 {
		t.Errorf("revokes %d: the second login did not revoke the first", s.iss.Local.Revokes.Load())
	}
	s.noSecrets(b, stored.RefreshToken)
	if !a.signedIn(s.test) {
		t.Errorf("stdio does not see the file sign-in: %s", s.stderr.String())
	}

	logins := len(s.stdout.String())
	for range 2 {
		if code := a.Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
			t.Fatalf("logout: exit %d: %s", code, s.stderr.String())
		}
	}
	if want := "Signed out of " + s.test.Issuer + "\nNot signed in to " + s.test.Issuer + "\n"; s.stdout.String()[logins:] != want {
		t.Errorf("stdout %q, want %q", s.stdout.String()[logins:], want)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || s.iss.Local.Alive(stored.SID) {
		t.Errorf("file %v, session alive %v", err, s.iss.Local.Alive(stored.SID))
	}
}

// TestLogin_StoreUnavailable: a store that is not available on the first
// Load holds no sign-in to revoke; only the Save decides that nothing can
// keep the sign-in (R15). logout then has nothing to revoke but still
// removes what it can.
func TestLogin_StoreUnavailable(t *testing.T) {
	down := fmt.Errorf("%w (no D-Bus)", auth.ErrStoreUnavailable)
	t.Run("login stored", func(t *testing.T) {
		s := newStand(t)
		s.store.loadErr = down
		if code := s.login(&browser{}, "--contour", "test"); code != 0 {
			t.Fatalf("exit %d: %s", code, s.stderr.String())
		}
		if _, ok := s.store.get(s.test.Issuer); !ok || s.iss.Local.Revokes.Load() != 0 {
			t.Errorf("stored %v, revokes %d", ok, s.iss.Local.Revokes.Load())
		}
	})
	t.Run("login nowhere to store", func(t *testing.T) {
		s := newStand(t)
		s.store.loadErr = down
		s.store.saveErr = down
		if code := s.login(&browser{}, "--contour", "test"); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(s.stderr.String(), "could not store the sign-in: "+down.Error()) || s.iss.Local.Revokes.Load() != 1 {
			t.Errorf("stderr %q, revokes %d", s.stderr.String(), s.iss.Local.Revokes.Load())
		}
	})
	for _, tt := range []struct {
		name, stdout string
		signedIn     bool
	}{
		{name: "logout nothing stored", stdout: "Not signed in to ISS\n"},
		{name: "logout entry removed", stdout: "Signed out of ISS\n", signedIn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			if tt.signedIn {
				s.signIn()
			}
			s.store.loadErr = down
			if code := s.app().Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
				t.Fatalf("exit %d: %s", code, s.stderr.String())
			}
			if want := strings.ReplaceAll(tt.stdout, "ISS", s.test.Issuer); s.stdout.String() != want || s.stderr.String() != "" {
				t.Errorf("stdout %q, stderr %q", s.stdout.String(), s.stderr.String())
			}
			if _, ok := s.store.get(s.test.Issuer); ok || s.iss.Local.Revokes.Load() != 0 {
				t.Errorf("stored %v, revokes %d", ok, s.iss.Local.Revokes.Load())
			}
		})
	}
}
