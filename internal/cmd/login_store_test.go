package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/server"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// keychainErr is an error of the keychain that means there is none:
// [auth.ErrStoreUnavailable], as the KeyringStore answers on Linux with no
// Secret Service.
type keychainErr string

func (e keychainErr) Error() string        { return string(e) }
func (e keychainErr) Is(target error) bool { return target == auth.ErrStoreUnavailable }

// userConfig points the user config directory at a new temporary one and
// returns it.
func userConfig(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, home)
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// defaultStore is an App with the default store (the keychain, else the
// sign-in file) in a temporary user config directory; s.store plays the
// keychain, injected: no global go-keyring mock. It returns the App and
// the sign-in file of contour "test".
func (s *stand) defaultStore() (*App, string) {
	s.t.Helper()
	cfg := userConfig(s.t)
	sum := sha256.Sum256([]byte(s.test.Issuer))
	a := s.app()
	a.Store = nil
	a.keyring = s.store
	return a, filepath.Join(cfg, "emma-mcp", "logins", hex.EncodeToString(sum[:])+".json")
}

// TestLogin_NoKeychain is R25 and AC5: on a machine with no keychain
// (headless Linux, WSL, a container, CI) the default store keeps the
// sign-in in a 0600 file of the user config directory with one warning per
// process; stdio uses it; logout removes it, and a second logout says
// "Not signed in".
func TestLogin_NoKeychain(t *testing.T) {
	s := newStand(t)
	a, path := s.defaultStore()
	dir := filepath.Dir(path)
	none := keychainErr("the keychain refused: The name org.freedesktop.secrets was not provided by any .service files")
	s.store.loadErr, s.store.saveErr, s.store.deleteErr = none, none, none

	b := &browser{}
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
		DPoPKey      string `json:"dpop_key"`
		Issuer       string `json:"issuer"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || stored.Issuer != s.test.Issuer || !s.iss.Local.Alive(stored.SID) {
		t.Fatalf("file: %v, issuer %q", err, stored.Issuer)
	}
	if key, err := oauth.ParseKey(stored.DPoPKey); err != nil || s.iss.Local.BoundKey(stored.RefreshToken) != key.Thumbprint() {
		t.Errorf("file key: %v, the session is bound to it %v", err, err == nil && s.iss.Local.BoundKey(stored.RefreshToken) == key.Thumbprint())
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		di, _ := os.Stat(dir)
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Errorf("modes: file %v, directory %v", fi.Mode().Perm(), di.Mode().Perm())
		}
	}
	warning := "emma-mcp: the system keychain is not available (" + string(none) + "): the sign-in is stored unencrypted in " +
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
	s.noSecrets(b, stored.RefreshToken, stored.DPoPKey)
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

// TestStdio_NoKeychainNoFile: stdio on a machine with no keychain and
// no sign-in file is signed out, with the usual note and no keychain
// error.
func TestStdio_NoKeychainNoFile(t *testing.T) {
	s := newStand(t)
	s.config(bareContext)
	a, _ := s.defaultStore()
	s.store.loadErr = keychainErr("the keychain refused: The name org.freedesktop.secrets was not provided by any .service files")
	if _, err := a.stdioServer(t.Context(), stdioInputs{}, server.Options{}); err != nil {
		t.Fatal(err)
	}
	if note := s.stderr.String(); !strings.Contains(note, "not signed in to "+s.test.Issuer) ||
		strings.Count(note, "\n") != 1 || strings.Contains(note, "keychain") {
		t.Errorf("stderr %q, want the one signed-out note", note)
	}
}

// TestLogin_LockedKeychain: a keychain that is there but locked (no answer
// in time, a pending prompt) is not "no keychain": login, its Save and
// logout fail as before, nothing goes to the plain-text file, and logout
// never says "Not signed in" while a sign-in stays in the keychain.
func TestLogin_LockedKeychain(t *testing.T) {
	locked := errors.New("the keychain gave no answer in 3s (locked?)")
	noFile := func(t *testing.T, s *stand, path string) {
		t.Helper()
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || strings.Contains(s.stderr.String(), "unencrypted") {
			t.Errorf("file %v, stderr %q", err, s.stderr.String())
		}
	}
	t.Run("login", func(t *testing.T) {
		s := newStand(t)
		a, path := s.defaultStore()
		s.store.loadErr = locked
		b := &browser{}
		a.Open = b.open
		if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if want := "cannot use the system keychain (" + locked.Error() + "): use a service app instead"; !strings.Contains(s.stderr.String(), want) ||
			s.iss.Local.CodeGrants.Load() != 0 || s.iss.Local.Revokes.Load() != 0 {
			t.Errorf("stderr %q, code grants %d, revokes %d", s.stderr.String(), s.iss.Local.CodeGrants.Load(), s.iss.Local.Revokes.Load())
		}
		noFile(t, s, path)
	})
	t.Run("login save", func(t *testing.T) {
		s := newStand(t)
		a, path := s.defaultStore()
		s.store.saveErr = locked
		b := &browser{}
		a.Open = b.open
		a.LoginTimeout = 10 * time.Second
		if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 1 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(s.stderr.String(), "could not store the sign-in: "+locked.Error()) || s.iss.Local.Revokes.Load() != 1 {
			t.Errorf("stderr %q, revokes %d", s.stderr.String(), s.iss.Local.Revokes.Load())
		}
		noFile(t, s, path)
	})
	for _, tt := range []struct {
		name, want    string
		load, deleted error
		revokes       int32
	}{
		{name: "logout", want: locked.Error(), load: locked},
		{name: "logout delete", want: "could not remove the stored sign-in: " + locked.Error(), deleted: locked, revokes: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			a, path := s.defaultStore()
			s.signIn()
			s.store.loadErr, s.store.deleteErr = tt.load, tt.deleted
			if code := a.Run(t.Context(), []string{"logout", "--contour", "test"}); code != 1 {
				t.Fatalf("exit %d: %s", code, s.stdout.String())
			}
			if !strings.Contains(s.stderr.String(), tt.want) || s.stdout.String() != "" || s.iss.Local.Revokes.Load() != tt.revokes {
				t.Errorf("stdout %q, stderr %q, revokes %d", s.stdout.String(), s.stderr.String(), s.iss.Local.Revokes.Load())
			}
			if _, ok := s.store.get(s.test.Issuer); !ok {
				t.Error("the keychain entry is gone")
			}
			noFile(t, s, path)
		})
	}
}

// TestLogin_FileNotRemovable: a login whose older file sign-in stays (it
// cannot be removed) or whose keychain refuses it fails, and leaves the
// store as it was: the keychain gets back the sign-in it held behind the
// file, or loses the new one when it held none, and the file sign-in stays
// the one in use, not revoked. The new sign-in is revoked unless it is
// inside the SSO session of a sign-in read before (the file's, or the
// keychain's behind it), which that would end. A keychain that cannot take
// the new one out again keeps it behind the file entry, and the error says
// so: the decision does not read the keychain that just failed.
func TestLogin_FileNotRemovable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes need a unix user other than root")
	}
	const (
		notKept   = "); the new one was not kept"
		stillKept = "), and the new one cannot be taken out of the keychain: keychain locked"
	)
	for _, tc := range []fileNotRemovable{
		{name: "another session", revokes: 1, wantEnd: notKept},
		{name: "same session", joins: fileSession, wantEnd: notKept},
		{name: "keychain keeps the new one, revoked", keychainLocked: true, revokes: 1, wantEnd: stillKept, keychain: holdsNew},
		{name: "keychain locked after the save", lockedAfterSave: true, revokes: 1, wantEnd: stillKept, keychain: holdsNew},
		{name: "behind the file, another session", hidden: true, revokes: 1, wantEnd: notKept, keychain: holdsHidden},
		{name: "joins the file's session, a keychain sign-in behind it", hidden: true, joins: fileSession, wantEnd: notKept, keychain: holdsHidden},
		{name: "joins the keychain sign-in behind the file", hidden: true, joins: hiddenSession, wantEnd: notKept, keychain: holdsHidden},
		{
			name: "joins the keychain sign-in behind the file, keychain refuses", hidden: true, joins: hiddenSession, keychainRefuses: true,
			wantEnd: "keychain refused", keychain: holdsHidden,
		},
		{
			// The new sign-in, of the keychain's session, stays behind the file.
			name: "joins the keychain sign-in behind the file, keychain locked after the save", hidden: true, joins: hiddenSession,
			lockedAfterSave: true, wantEnd: stillKept, keychain: holdsNew,
		},
	} {
		t.Run(tc.name, func(t *testing.T) { loginFileNotRemovable(t, tc) })
	}
}

// fileNotRemovable is a case of TestLogin_FileNotRemovable.
type fileNotRemovable struct {
	name            string
	hidden          bool       // the file hides a keychain sign-in (twoSessions)
	joins           ssoSession // the SSO session the new sign-in is in
	keychainRefuses bool       // the keychain refuses to save the new sign-in
	keychainLocked  bool       // the keychain cannot take the new sign-in out again
	lockedAfterSave bool       // every keychain call fails once the new sign-in is saved
	revokes         int32      // revocations of the new sign-in
	wantEnd         string
	keychain        keychainHolds // what the keychain holds after the login
}

// ssoSession is the SSO session a new sign-in of a test is in.
type ssoSession int

const (
	newSession    ssoSession = iota // a session of its own
	fileSession                     // the session of the file's sign-in
	hiddenSession                   // the session of the keychain sign-in behind the file
)

// keychainHolds is what the keychain of a test holds after a login.
type keychainHolds int

const (
	holdsNothing keychainHolds = iota
	holdsNew                   // the new sign-in
	holdsHidden                // the sign-in it held behind the file before
)

func loginFileNotRemovable(t *testing.T, tc fileNotRemovable) {
	t.Helper()
	s := newStand(t)
	var (
		a                 *App
		path, sid, keySID string
		hidden            auth.Session
	)
	if tc.hidden {
		a, path, sid, keySID = s.twoSessions()
		hidden, _ = s.store.get(s.test.Issuer)
	} else {
		a, path = s.defaultStore()
		var rt string
		rt, sid = s.iss.Local.NewSession(testKey.Thumbprint())
		if err := auth.NewFileStoreIn(filepath.Dir(path)).Save(s.test.Issuer, auth.Session{RefreshToken: rt, SID: sid, Key: testKey}); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	switch tc.joins {
	case fileSession:
		s.iss.Local.Shape(testutil.TokenShape{SID: sid})
	case hiddenSession:
		s.iss.Local.Shape(testutil.TokenShape{SID: keySID})
	}
	if tc.keychainRefuses {
		s.store.saveErr = errors.New("keychain refused")
	}
	if tc.keychainLocked {
		s.store.deleteErr = errors.New("keychain locked")
	}
	if tc.lockedAfterSave {
		s.store.lockAfterSave = errors.New("keychain locked")
	}
	b := &browser{}
	a.Open = b.open
	a.LoginTimeout = 10 * time.Second
	if code := a.Run(t.Context(), []string{"login", "--contour", "test"}); code != 1 {
		t.Fatalf("exit %d: %s", code, s.stdout.String())
	}
	want := "could not store the sign-in: the older sign-in in " + path + " cannot be removed ("
	if tc.keychainRefuses {
		want = "could not store the sign-in: "
	}
	if !strings.Contains(s.stderr.String(), want) || !strings.Contains(s.stderr.String(), tc.wantEnd) ||
		s.iss.Local.Revokes.Load() != tc.revokes {
		t.Errorf("stderr %q, revokes %d", s.stderr.String(), s.iss.Local.Revokes.Load())
	}
	got, ok := s.store.get(s.test.Issuer)
	switch tc.keychain {
	case holdsNothing:
		ok = !ok
	case holdsNew:
		ok = ok && got != hidden && got.SID != sid
	case holdsHidden:
		ok = ok && got == hidden && slices.Contains(a.store().Sessions(s.test.Issuer), hidden)
	}
	if !ok {
		t.Errorf("the keychain holds %v, want case %d", got, tc.keychain)
	}
	if got, err := a.store().Load(s.test.Issuer); err != nil || got.SID != sid || !s.iss.Local.Alive(sid) {
		t.Errorf("the file sign-in is not the one in use: Load %v, %v; alive %v", got.SID, err, s.iss.Local.Alive(sid))
	}
	if tc.hidden && !s.iss.Local.Alive(keySID) {
		t.Error("the SSO session of the keychain sign-in behind the file was ended")
	}
}

// TestLogin_FileUnreadable: a sign-in file that cannot be read is named as
// such, not as a keychain problem; login and logout stop on it.
func TestLogin_FileUnreadable(t *testing.T) {
	s := newStand(t)
	a, path := s.defaultStore()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	b := &browser{}
	a.Open = b.open
	want := "cannot read the stored sign-in (" + path + "): "
	for _, cmd := range []string{"login", "logout"} {
		before := len(s.stderr.String())
		if code := a.Run(t.Context(), []string{cmd, "--contour", "test"}); code != 1 {
			t.Fatalf("%s: exit %d", cmd, code)
		}
		if got := s.stderr.String()[before:]; !strings.Contains(got, want) || !strings.Contains(got, "; remove "+path+" by hand") ||
			strings.Contains(got, "keychain") {
			t.Errorf("%s: stderr %q, want %q", cmd, got, want)
		}
	}
	if s.iss.Local.CodeGrants.Load() != 0 || s.stdout.String() != "" {
		t.Errorf("code grants %d, stdout %q", s.iss.Local.CodeGrants.Load(), s.stdout.String())
	}
}

// TestLogin_HelpNamesTheStore: the login and logout help say where the
// sign-in is kept: the keychain, or the file of the user config directory;
// with no user config directory, its placeholder.
func TestLogin_HelpNamesTheStore(t *testing.T) {
	oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	where := func(dir string) string {
		return oneLine("in the system keychain (service emma-mcp, one entry per contour), or, on a machine with no keychain, " +
			"in a file readable only by your user (" + dir + ")")
	}
	check := func(dir string) {
		t.Helper()
		a := &App{}
		for name, long := range map[string]string{"login": a.loginCmd().Long, "logout": a.logoutCmd().Long} {
			if !strings.Contains(oneLine(long), where(dir)) {
				t.Errorf("%s help %q, want %q", name, oneLine(long), where(dir))
			}
		}
	}
	check(filepath.Join(userConfig(t), "emma-mcp", "logins"))
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, "")
	}
	check("<UserConfigDir>/emma-mcp/logins")
}

// TestLogout_UnreadableGoneBeforeDelete: an unreadable entry that another
// logout removes before this one gets to it ends in "Not signed in".
func TestLogout_UnreadableGoneBeforeDelete(t *testing.T) {
	s := newStand(t)
	s.store.loadErr = auth.ErrUnreadable
	if code := s.app().Run(t.Context(), []string{"logout"}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if want := "Not signed in to " + s.test.Issuer + "\n"; s.stdout.String() != want || s.stderr.String() != "" {
		t.Errorf("stdout %q, stderr %q", s.stdout.String(), s.stderr.String())
	}
	if r := s.iss.Local.Revokes.Load(); r != 0 {
		t.Errorf("revokes %d", r)
	}
}
