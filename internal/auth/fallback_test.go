package auth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// unavailable is a keychain error that means there is no keychain.
type unavailable string

func (u unavailable) Error() string        { return string(u) }
func (u unavailable) Is(target error) bool { return target == ErrStoreUnavailable }

const noDBus = unavailable("the keychain refused: no D-Bus")

// keyStore is a keychain Store in memory: err, when set, is what every
// call answers; saveErr and deleteErr fail the saves or Delete only.
type keyStore struct {
	mu                      sync.Mutex
	m                       map[string]Session
	err, saveErr, deleteErr error
	saves                   int
}

func newKeyStore() *keyStore { return &keyStore{m: map[string]Session{}} }

// firstErr is the first of errs that is not nil.
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (k *keyStore) Load(issuer string) (Session, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return Session{}, k.err
	}
	s, ok := k.m[issuer]
	if !ok {
		return Session{}, ErrNotSignedIn
	}
	return s, nil
}

func (k *keyStore) Save(issuer string, s Session) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := firstErr(k.err, k.saveErr); err != nil {
		return err
	}
	k.saves++
	k.m[issuer] = s
	return nil
}

func (k *keyStore) SaveIfSession(issuer string, s Session) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := firstErr(k.err, k.saveErr); err != nil {
		return err
	}
	cur, ok := k.m[issuer]
	switch {
	case !ok:
		return ErrNotSignedIn
	case cur.SID != s.SID:
		return ErrOtherLogin
	}
	k.saves++
	k.m[issuer] = s
	return nil
}

func (k *keyStore) Delete(issuer string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := firstErr(k.err, k.deleteErr); err != nil {
		return err
	}
	if _, ok := k.m[issuer]; !ok {
		return ErrNotSignedIn
	}
	delete(k.m, issuer)
	return nil
}

func (k *keyStore) Sessions(issuer string) []Session { return sessionOf(k.Load(issuer)) }

func (k *keyStore) get(issuer string) (Session, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.m[issuer]
	return s, ok
}

// fallback is a FallbackStore over a keychain in memory and files in a
// temporary directory, with its warnings.
func fallback(t *testing.T) (*FallbackStore, *keyStore, *FileStore, *bytes.Buffer) {
	t.Helper()
	k := newKeyStore()
	f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
	var warn bytes.Buffer
	return NewFallbackStore(k, f, &warn), k, f, &warn
}

func noFileWarning(want string) string {
	return "emma-mcp: the system keychain is not available (the keychain refused: no D-Bus): the sign-in is stored unencrypted in " +
		want + ", readable only by your user\n"
}

// TestFallbackStore_NoKeychain is R10, R11, R30 and R21: with no keychain
// a login goes to the file with one warning naming the path only, and the
// next Load, refresh and login use the file without another warning.
func TestFallbackStore_NoKeychain(t *testing.T) {
	fb, k, f, warn := fallback(t)
	k.err = noDBus
	s := Session{RefreshToken: offlineToken(), SID: "sid-1"}
	if err := fb.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Load(testIssuer); err != nil || got != s {
		t.Fatalf("file holds %v, %v", got, err)
	}
	if warn.String() != noFileWarning(f.Path(testIssuer)) {
		t.Errorf("warning %q", warn.String())
	}
	if strings.Contains(warn.String(), s.RefreshToken) {
		t.Error("the warning shows the refresh token")
	}
	if got, err := fb.Load(testIssuer); err != nil || got != s {
		t.Errorf("Load = %v, %v", got, err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "r2", SID: "sid-1"}); err != nil {
		t.Errorf("SaveIfSession: %v", err)
	}
	if err := fb.Save(testIssuer, Session{RefreshToken: "r3", SID: "sid-2"}); err != nil {
		t.Errorf("second Save: %v", err)
	}
	if err := fb.Save(testIssuer+"-other", Session{RefreshToken: "r4", SID: "sid-3"}); err != nil {
		t.Errorf("Save of another contour: %v", err)
	}
	if got, _ := f.Load(testIssuer); got.SID != "sid-2" {
		t.Errorf("file holds %v after the second login", got)
	}
	if strings.Count(warn.String(), "the system keychain is not available") != 1 {
		t.Errorf("warned %q", warn.String())
	}
}

// TestFallbackStore_NoKeychainNoFile is R12: with no keychain and no file
// nothing is stored: Load is "not signed in" (stdio then uses the service
// app, with no keychain note), and so is a refresh after a logout, as the
// Store contract says.
func TestFallbackStore_NoKeychainNoFile(t *testing.T) {
	fb, k, _, warn := fallback(t)
	k.err = noDBus
	if _, err := fb.Load(testIssuer); err != ErrNotSignedIn { //nolint:errorlint // the sentinel itself, no keychain error in it
		t.Errorf("Load: %v", err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "r", SID: "s"}); err != ErrNotSignedIn { //nolint:errorlint // the sentinel itself, no keychain error in it
		t.Errorf("SaveIfSession: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warned %q", warn.String())
	}
}

// TestFallbackStore_FileWins is R13: with an entry in both stores the
// file's is the session; a refresh writes to the file only, and only over
// its own sid.
func TestFallbackStore_FileWins(t *testing.T) {
	fb, k, f, _ := fallback(t)
	k.m[testIssuer] = Session{RefreshToken: "rk", SID: "keychain"}
	if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file"}); err != nil {
		t.Fatal(err)
	}
	if got, err := fb.Load(testIssuer); err != nil || got.SID != "file" {
		t.Errorf("Load = %v, %v", got, err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "rk2", SID: "keychain"}); !errors.Is(err, ErrOtherLogin) {
		t.Errorf("SaveIfSession of the keychain's sid: %v", err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "rf2", SID: "file"}); err != nil {
		t.Errorf("SaveIfSession of the file's sid: %v", err)
	}
	if got, _ := f.Load(testIssuer); got.RefreshToken != "rf2" {
		t.Errorf("file holds %v", got)
	}
	if got, _ := k.get(testIssuer); got.RefreshToken != "rk" || k.saves != 0 {
		t.Errorf("keychain holds %v after %d saves", got, k.saves)
	}
}

// TestFallbackStore_Sessions: every readable session of both stores is
// listed, the file's first; an unreadable file entry or a keychain that
// does not answer contributes none, and Load's own answer does not matter.
func TestFallbackStore_Sessions(t *testing.T) {
	fileS, keyS := Session{RefreshToken: "rf", SID: "file"}, Session{RefreshToken: "rk", SID: "keychain"}
	for _, tc := range []struct {
		name       string
		file, key  bool
		unreadable bool
		keyErr     error
		want       []Session
	}{
		{name: "both", file: true, key: true, want: []Session{fileS, keyS}},
		{name: "file only", file: true, want: []Session{fileS}},
		{name: "keychain only", key: true, want: []Session{keyS}},
		{name: "unreadable file hides nothing", key: true, unreadable: true, want: []Session{keyS}},
		{name: "keychain not available", file: true, key: true, keyErr: noDBus, want: []Session{fileS}},
		{name: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fb, k, f, _ := fallback(t)
			if tc.file {
				if err := f.Save(testIssuer, fileS); err != nil {
					t.Fatal(err)
				}
			}
			if tc.unreadable {
				if err := os.MkdirAll(filepath.Dir(f.Path(testIssuer)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f.Path(testIssuer), []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.key {
				k.m[testIssuer] = keyS
			}
			k.err = tc.keyErr
			got := fb.Sessions(testIssuer)
			if len(got) != len(tc.want) {
				t.Fatalf("Sessions = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("Sessions[%d] = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestFallbackStore_KeychainReplacesFile: a login stored in the keychain
// removes the file's older login, with no warning; a file it cannot
// remove fails the login, which would otherwise stay hidden behind it.
func TestFallbackStore_KeychainReplacesFile(t *testing.T) {
	fb, k, f, warn := fallback(t)
	if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file"}); err != nil {
		t.Fatal(err)
	}
	if err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "keychain"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.Path(testIssuer)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file login is still there: %v", err)
	}
	if got, err := fb.Load(testIssuer); err != nil || got.SID != "keychain" {
		t.Errorf("Load = %v, %v", got, err)
	}
	if got, _ := k.get(testIssuer); got.SID != "keychain" {
		t.Errorf("keychain holds %v", got)
	}
	if err := fb.Save(testIssuer, Session{RefreshToken: "rk2", SID: "keychain2"}); err != nil {
		t.Errorf("Save with no file: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warned %q", warn.String())
	}

	writeEntry(t, filepath.Dir(f.Path(testIssuer)), testIssuer, `{"v":3,"issuer":"`+testIssuer+`"}`)
	err := fb.Save(testIssuer, Session{RefreshToken: "rk3", SID: "keychain3"})
	if want := "the sign-in already stored in " + f.Path(testIssuer) + " cannot be removed: "; !errors.Is(err, ErrNewerLogin) ||
		!strings.HasPrefix(err.Error(), want) {
		t.Errorf("Save over a newer file: %v, want %q", err, want)
	}
	if got, _ := k.get(testIssuer); got.SID != "keychain2" || k.saves != 2 {
		t.Errorf("keychain holds %v after %d saves: the login was written behind the file", got, k.saves)
	}
}

// TestFallbackStore_FileNotRemovable: a file entry that cannot be removed
// (its directory read-only) fails the login before the keychain is
// written: no keychain entry stays hidden behind the file.
func TestFallbackStore_FileNotRemovable(t *testing.T) {
	unixOnly(t)
	fb, k, f, warn := fallback(t)
	old := Session{RefreshToken: "rf", SID: "file"}
	if err := f.Save(testIssuer, old); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(f.Path(testIssuer))
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "keychain"})
	if want := "the sign-in already stored in " + f.Path(testIssuer) + " cannot be removed: "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("Save: %v, want %q", err, want)
	}
	if _, ok := k.get(testIssuer); ok || k.saves != 0 || warn.Len() != 0 {
		t.Errorf("keychain written (%v, %d saves), warned %q", ok, k.saves, warn.String())
	}
	if got, err := fb.Load(testIssuer); err != nil || got != old {
		t.Errorf("Load = %v, %v", got, err)
	}
}

// TestFallbackStore_KeychainRefusesOverFile: the file entry is removed
// before the keychain is written; a keychain that then refuses (locked)
// fails the login and puts the file entry back, so a failed login loses
// no sign-in. With no keychain the new login replaces the file entry.
func TestFallbackStore_KeychainRefusesOverFile(t *testing.T) {
	fb, k, f, warn := fallback(t)
	old := Session{RefreshToken: "rf", SID: "file"}
	if err := f.Save(testIssuer, old); err != nil {
		t.Fatal(err)
	}
	locked := errors.New("the keychain gave no answer in 3s (locked?)")
	k.saveErr = locked
	if err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "keychain"}); err != locked { //nolint:errorlint // the keychain's own error, not wrapped
		t.Errorf("Save: %v", err)
	}
	if got, err := f.Load(testIssuer); err != nil || got != old || warn.Len() != 0 {
		t.Errorf("file holds %v, %v; warned %q", got, err, warn.String())
	}
	k.saveErr = noDBus
	s := Session{RefreshToken: "rn", SID: "new"}
	if err := fb.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Load(testIssuer); err != nil || got != s {
		t.Errorf("file holds %v, %v", got, err)
	}
}

// lockingKeychain is a keychain that refuses a login and, in that very
// moment, leaves the sign-in directory read-only.
type lockingKeychain struct {
	Store
	dir string
	err error
}

func (l *lockingKeychain) Save(string, Session) error {
	_ = os.Chmod(l.dir, 0o500) //nolint:gosec // a test directory, made read-only and back
	return l.err
}

// TestFallbackStore_OldLoginNotPutBack: a keychain that refuses after the
// file entry was removed, with a file that can then not be written, names
// both: the keychain's refusal and the previous sign-in lost.
func TestFallbackStore_OldLoginNotPutBack(t *testing.T) {
	unixOnly(t)
	f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
	if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(f.Path(testIssuer))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	locked := errors.New("the keychain gave no answer in 3s (locked?)")
	var warn bytes.Buffer
	fb := NewFallbackStore(&lockingKeychain{Store: newKeyStore(), dir: dir, err: locked}, f, &warn)
	err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "keychain"})
	if !errors.Is(err, locked) || !strings.Contains(err.Error(), ", and the previous sign-in could not be put back: cannot write the sign-in file") {
		t.Errorf("Save: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warned %q", warn.String())
	}
}

// logoutBeforeSave is a Store whose first refresh save finds the entry
// removed: a logout exactly between a refresh and its save.
type logoutBeforeSave struct {
	Store
	once sync.Once
}

func (l *logoutBeforeSave) SaveIfSession(issuer string, s Session) error {
	l.once.Do(func() { _ = l.Delete(issuer) })
	return l.Store.SaveIfSession(issuer, s)
}

// TestUserTokens_LogoutDuringRefreshNoKeychain is the logout race of
// TestUserTokens_LogoutDuringRefresh on a machine with no keychain: the
// file entry removed while a refresh ran is "not signed in", the same
// answer, and is not written again.
func TestUserTokens_LogoutDuringRefreshNoKeychain(t *testing.T) {
	iss := testutil.NewIssuer(t)
	fb, k, f, _ := fallback(t)
	k.err = noDBus
	rt, sid := iss.Local.NewSession()
	if err := f.Save(iss.URL(), Session{RefreshToken: rt, SID: sid}); err != nil {
		t.Fatal(err)
	}
	var tokenWarn bytes.Buffer
	u := NewUserTokens(testRealm(iss), &logoutBeforeSave{Store: fb}, &syncWriter{w: &tokenWarn})
	_, err := u.Token(context.Background())
	if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "not signed in to "+iss.URL()) {
		t.Errorf("Token: %v", err)
	}
	if _, err := os.Stat(f.Path(iss.URL())); !errors.Is(err, os.ErrNotExist) || tokenWarn.Len() != 0 {
		t.Errorf("file %v, warned %q: the logout was undone", err, tokenWarn.String())
	}
}

// TestFallbackStore_KeychainNewer: a newer keychain entry is never
// replaced, by the keychain or the file.
func TestFallbackStore_KeychainNewer(t *testing.T) {
	fb, k, f, warn := fallback(t)
	k.saveErr = ErrNewerLogin
	if err := fb.Save(testIssuer, Session{RefreshToken: "r", SID: "s"}); !errors.Is(err, ErrNewerLogin) {
		t.Errorf("Save: %v", err)
	}
	if _, err := os.Stat(f.Path(testIssuer)); !errors.Is(err, os.ErrNotExist) || warn.Len() != 0 {
		t.Errorf("file %v, warned %q", err, warn)
	}
}

// TestFallbackStore_NowhereToStore is R15: with no keychain and a file it
// cannot write, Save names both failures and nothing is stored.
func TestFallbackStore_NowhereToStore(t *testing.T) {
	unixOnly(t)
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	k := newKeyStore()
	k.err = noDBus
	var warn bytes.Buffer
	fb := NewFallbackStore(k, NewFileStoreIn(filepath.Join(parent, "logins")), &warn)
	err := fb.Save(testIssuer, Session{RefreshToken: "r", SID: "s"})
	if !errors.Is(err, ErrStoreUnavailable) || !strings.Contains(err.Error(), "no D-Bus") ||
		!strings.Contains(err.Error(), "cannot create the sign-in directory") {
		t.Errorf("Save: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warned %q", warn.String())
	}
}

// TestFallbackStore_Delete: a logout removes the login from both stores;
// a keychain that is not there does not fail it when the file answered;
// "not signed in" only when neither held one; a newer entry is kept.
func TestFallbackStore_Delete(t *testing.T) {
	const (
		fileEntry = "entry"
		fileNone  = "none"
		fileNewer = "newer"
		fileIO    = "io"
	)
	for _, tc := range []struct {
		file    string
		keyErr  error // nil: the keychain holds an entry
		want    error
		wantMsg string
	}{
		{file: fileEntry},
		{file: fileEntry, keyErr: ErrNotSignedIn},
		{file: fileEntry, keyErr: noDBus},
		{file: fileEntry, keyErr: ErrNewerLogin, want: ErrNewerLogin},
		{file: fileNone},
		{file: fileNone, keyErr: ErrNotSignedIn, want: ErrNotSignedIn},
		{file: fileNone, keyErr: noDBus, want: ErrNotSignedIn},
		{file: fileNone, keyErr: ErrNewerLogin, want: ErrNewerLogin},
		{file: fileNewer, want: ErrNewerLogin},
		{file: fileNewer, keyErr: ErrNotSignedIn, want: ErrNewerLogin},
		{file: fileNewer, keyErr: noDBus, want: ErrNewerLogin},
		{file: fileIO, keyErr: noDBus, wantMsg: "cannot remove the sign-in file: "},
		{file: fileIO, keyErr: ErrNotSignedIn, wantMsg: "cannot remove the sign-in file: "},
	} {
		t.Run(tc.file+"/"+errName(tc.keyErr), func(t *testing.T) {
			if tc.file == fileIO {
				unixOnly(t)
			}
			fb, k, f, _ := fallback(t)
			dir := filepath.Dir(f.Path(testIssuer))
			switch tc.file {
			case fileEntry, fileIO:
				if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file"}); err != nil {
					t.Fatal(err)
				}
			case fileNewer:
				writeEntry(t, dir, testIssuer, `{"v":3,"issuer":"`+testIssuer+`"}`)
			}
			if tc.file == fileIO {
				if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
			}
			if tc.keyErr == nil {
				k.m[testIssuer] = Session{RefreshToken: "rk", SID: "keychain"}
			} else if !errors.Is(tc.keyErr, ErrNotSignedIn) {
				k.deleteErr = tc.keyErr
			}
			err := fb.Delete(testIssuer)
			switch {
			case tc.wantMsg != "":
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantMsg) {
					t.Errorf("Delete = %v, want %s…", err, tc.wantMsg)
				}
			case tc.want == nil:
				if err != nil {
					t.Errorf("Delete = %v", err)
				}
			case !errors.Is(err, tc.want):
				t.Errorf("Delete = %v, want %v", err, tc.want)
			}
			_, kept := k.get(testIssuer)
			if tc.keyErr == nil && kept {
				t.Error("the keychain entry is still there")
			}
			if _, err := os.Stat(f.Path(testIssuer)); tc.file == fileEntry && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file is still there: %v", err)
			}
		})
	}
}

func errName(err error) string {
	if err == nil {
		return "keychain-entry"
	}
	return strings.ReplaceAll(err.Error(), " ", "-")
}

// TestFallbackStore_RealKeyring is R10 through the real KeyringStore: a
// keychain with no backend (go-keyring's unsupported platform; on Linux a
// missing Secret Service, see TestNoKeychain) is ErrStoreUnavailable, so
// with no file Load is "not signed in" and the login goes to the file. The
// backend is injected: no global mock.
func TestFallbackStore_RealKeyring(t *testing.T) {
	f := NewFileStoreIn(t.TempDir())
	var warn bytes.Buffer
	fb := NewFallbackStore(&KeyringStore{backend: &brokenKeyring{err: keyring.ErrUnsupportedPlatform}, timeout: time.Second}, f, &warn)
	if _, err := fb.Load(testIssuer); err != ErrNotSignedIn { //nolint:errorlint // the sentinel itself, no keychain error in it
		t.Errorf("Load with no keychain and no file: %v", err)
	}
	s := Session{RefreshToken: "r", SID: "s"}
	if err := fb.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if got, err := fb.Load(testIssuer); err != nil || got != s {
		t.Errorf("Load = %v, %v", got, err)
	}
	want := "emma-mcp: the system keychain is not available (the keychain refused: " + keyring.ErrUnsupportedPlatform.Error() + "): " +
		"the sign-in is stored unencrypted in " + f.Path(testIssuer) + ", readable only by your user\n"
	if warn.String() != want {
		t.Errorf("warning %q", warn.String())
	}
	if err := fb.Delete(testIssuer); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if err := fb.Delete(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Delete again: %v", err)
	}
}

// TestUserTokens_FileAndOldKeychain is R26: a version 1 keychain entry
// and a newer login in the file: refreshes use and rotate the file, the
// old entry is left alone and nothing is warned.
func TestUserTokens_FileAndOldKeychain(t *testing.T) {
	mockKeyring(t)
	iss := testutil.NewIssuer(t)
	old := `{"v":1,"sid":"old","refresh_token":"r","dpop_key":"AAAA"}`
	if err := keyring.Set("emma-mcp", iss.URL(), old); err != nil {
		t.Fatal(err)
	}
	f := NewFileStoreIn(t.TempDir())
	rt, sid := iss.Local.NewSession()
	if err := f.Save(iss.URL(), Session{RefreshToken: rt, SID: sid}); err != nil {
		t.Fatal(err)
	}
	var storeWarn, tokenWarn bytes.Buffer
	u := NewUserTokens(testRealm(iss), NewFallbackStore(NewKeyringStore(), f, &storeWarn), &syncWriter{w: &tokenWarn})
	for range 2 {
		tok, err := u.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		u.Invalidate(tok)
	}
	if got, err := f.Load(iss.URL()); err != nil || got.SID != sid || got.RefreshToken == rt {
		t.Errorf("file holds %v, %v", got, err)
	}
	if raw, _ := keyring.Get("emma-mcp", iss.URL()); raw != old {
		t.Error("the version 1 keychain entry changed")
	}
	if iss.Local.Refreshes.Load() != 2 || storeWarn.Len() != 0 || tokenWarn.Len() != 0 {
		t.Errorf("refreshes %d, warnings %q %q", iss.Local.Refreshes.Load(), storeWarn.String(), tokenWarn.String())
	}
}

// stallingKeyring answers the first Get and hangs on the next ones until
// the test ends: a keychain that locks between a Load and a save.
type stallingKeyring struct {
	mu     sync.Mutex
	stored string
	gets   int
	stall  chan struct{}
}

func (s *stallingKeyring) Get(string, string) (string, error) {
	s.mu.Lock()
	s.gets++
	n := s.gets
	s.mu.Unlock()
	if n > 1 {
		<-s.stall
	}
	return s.stored, nil
}
func (s *stallingKeyring) Set(string, string, string) error { return nil }
func (s *stallingKeyring) Delete(string, string) error      { return nil }

// TestUserTokens_KeychainStallsOnSave is R27: a session loaded from the
// keychain whose save times out is the keychain's error, one warning, and
// the access token is still served; nothing falls through to the file.
func TestUserTokens_KeychainStallsOnSave(t *testing.T) {
	iss := testutil.NewIssuer(t)
	rt, sid := iss.Local.NewSession()
	b := &stallingKeyring{stored: `{"v":2,"sid":"` + sid + `","refresh_token":"` + rt + `"}`, stall: make(chan struct{})}
	t.Cleanup(func() { close(b.stall) })
	f := NewFileStoreIn(t.TempDir())
	var storeWarn, tokenWarn bytes.Buffer
	fb := NewFallbackStore(&KeyringStore{backend: b, timeout: 50 * time.Millisecond}, f, &storeWarn)
	u := NewUserTokens(testRealm(iss), fb, &syncWriter{w: &tokenWarn})
	tok, err := u.Token(context.Background())
	if err != nil || !iss.Local.Issued(tok) {
		t.Fatalf("Token: %v", err)
	}
	if want := "emma-mcp: refreshed the login but could not save it: the keychain gave no answer in 50ms (locked?)\n"; tokenWarn.String() != want {
		t.Errorf("warning %q, want %q", tokenWarn.String(), want)
	}
	if _, err := os.Stat(f.Path(iss.URL())); !errors.Is(err, os.ErrNotExist) || storeWarn.Len() != 0 {
		t.Errorf("file %v, store warning %q", err, storeWarn.String())
	}
}
