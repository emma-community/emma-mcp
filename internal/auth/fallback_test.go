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
// call answers; saveErr fails the saves only, deleteErr the deletes and
// the take-backs of a login (DeleteIfSession, ReplaceIfSession) only.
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

func (k *keyStore) DeleteIfSession(issuer string, s Session) error {
	return k.ifSession(issuer, s, func() { delete(k.m, issuer) })
}

func (k *keyStore) ReplaceIfSession(issuer string, s, prev Session) error {
	return k.ifSession(issuer, s, func() { k.m[issuer] = prev })
}

// ifSession runs op, holding the lock, only when the entry of issuer is s.
func (k *keyStore) ifSession(issuer string, s Session, op func()) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := firstErr(k.err, k.deleteErr); err != nil {
		return err
	}
	cur, ok := k.m[issuer]
	switch {
	case !ok:
		return ErrNotSignedIn
	case cur != s:
		return ErrOtherLogin
	}
	op()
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
	s := Session{RefreshToken: offlineToken(), SID: "sid-1", Key: testKey}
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
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "r2", SID: "sid-1", Key: testKey}); err != nil {
		t.Errorf("SaveIfSession: %v", err)
	}
	if err := fb.Save(testIssuer, Session{RefreshToken: "r3", SID: "sid-2", Key: testKey}); err != nil {
		t.Errorf("second Save: %v", err)
	}
	if err := fb.Save(testIssuer+"-other", Session{RefreshToken: "r4", SID: "sid-3", Key: testKey}); err != nil {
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
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); err != ErrNotSignedIn { //nolint:errorlint // the sentinel itself, no keychain error in it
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
	k.m[testIssuer] = Session{RefreshToken: "rk", SID: "keychain", Key: testKey}
	if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	if got, err := fb.Load(testIssuer); err != nil || got.SID != "file" {
		t.Errorf("Load = %v, %v", got, err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "rk2", SID: "keychain", Key: testKey}); !errors.Is(err, ErrOtherLogin) {
		t.Errorf("SaveIfSession of the keychain's sid: %v", err)
	}
	if err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "rf2", SID: "file", Key: testKey}); err != nil {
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
	fileS, keyS := Session{RefreshToken: "rf", SID: "file", Key: testKey}, Session{RefreshToken: "rk", SID: "keychain", Key: testKey}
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

// lockingKeychain is a keychain whose Save, in that very moment, leaves
// the sign-in directory read-only: from then on a file there can be
// neither written nor removed.
type lockingKeychain struct {
	Keychain
	dir string
}

func (l *lockingKeychain) Save(issuer string, s Session) error {
	err := l.Keychain.Save(issuer, s)
	_ = os.Chmod(l.dir, 0o500) //nolint:gosec // a test directory, made read-only and back
	return err
}

// goneKeychain is a keychain whose DeleteIfSession finds the entry
// removed by another process: it removes it, then answers ErrNotSignedIn.
type goneKeychain struct {
	Keychain
}

func (g *goneKeychain) DeleteIfSession(issuer string, s Session) error {
	_ = g.Keychain.DeleteIfSession(issuer, s)
	return ErrNotSignedIn
}

// racingKeychain is a keychain where another process writes its entry
// (meanwhile) just before the rollback of ours, whether that removes the
// login or puts back the entry before it.
type racingKeychain struct {
	Keychain
	meanwhile func()
	once      sync.Once
}

func (r *racingKeychain) DeleteIfSession(issuer string, s Session) error {
	r.once.Do(r.meanwhile)
	return r.Keychain.DeleteIfSession(issuer, s)
}

func (r *racingKeychain) ReplaceIfSession(issuer string, s, prev Session) error {
	r.once.Do(r.meanwhile)
	return r.Keychain.ReplaceIfSession(issuer, s, prev)
}

// TestFallbackStore_Save: a login goes to the keychain, then removes the
// file's older one, which Load reads first, with no warning. A keychain
// that refuses, or a file entry that can then be neither removed nor
// written, fails the login, and Load still returns the sign-in stored
// before; a file entry that stays gives the keychain back the entry it
// held before the login, or takes the new one out when it held none, and
// the error says so, or that the keychain kept it; a newer login saved to
// the keychain in between is left there. With no
// keychain the login replaces the file entry and warns.
func TestFallbackStore_Save(t *testing.T) {
	old, s := Session{RefreshToken: "rf", SID: "file", Key: testKey}, Session{RefreshToken: "rk", SID: "new", Key: testKey}
	other, sameSID := Session{RefreshToken: "ro", SID: "other", Key: testKey}, Session{RefreshToken: "ro", SID: s.SID, Key: testKey}
	behind := Session{RefreshToken: "rb", SID: "behind", Key: testKey}
	locked := errors.New("the keychain gave no answer in 3s (locked?)")
	const (
		fileNone  = "none"
		fileOld   = "old"
		fileNewer = "newer"
	)
	for _, tc := range []struct {
		name         string
		file         string
		key          Session // the keychain entry before the login, none when zero
		keySaveErr   error   // the keychain's answer to the login
		keyDeleteErr error   // the keychain's answer to taking the login out again
		keyGone      bool    // the keychain entry is gone before that (another logout)
		otherLogin   Session // another login saves this session to the keychain before that
		readOnly     bool    // the sign-in directory is read-only from the keychain's answer on
		wantErr      error
		wantMsg      string // the start of the error, {path} the file
		wantEnd      string // the end of the error
		wantLoad     Session
		wantLoadErr  error
		wantKey      Session // what the keychain holds, nothing when zero
		wantFileGone bool
		wantWarn     bool
	}{
		{name: "keychain, no file entry", file: fileNone, wantLoad: s, wantKey: s, wantFileGone: true},
		{name: "keychain over the file entry", file: fileOld, wantLoad: s, wantKey: s, wantFileGone: true},
		{
			name: "keychain, file entry not removable", file: fileOld, readOnly: true,
			wantMsg: "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ", wantEnd: "); the new one was not kept",
			wantLoad: old,
		},
		{
			name: "keychain, file entry not removable, nor the keychain's", file: fileOld, readOnly: true, keyDeleteErr: locked, wantErr: locked,
			wantMsg:  "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ",
			wantEnd:  "), and the new one cannot be taken out of the keychain: " + locked.Error(),
			wantLoad: old, wantKey: s,
		},
		{
			name: "keychain, file entry not removable, another login meanwhile", file: fileOld, readOnly: true, otherLogin: other,
			wantMsg: "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ", wantEnd: "); the new one was not kept",
			wantLoad: old, wantKey: other,
		},
		{
			name: "keychain, file entry not removable, another login of the same session meanwhile", file: fileOld, readOnly: true, otherLogin: sameSID,
			wantMsg: "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ", wantEnd: "); the new one was not kept",
			wantLoad: old, wantKey: sameSID,
		},
		{
			name: "keychain, newer file entry", file: fileNewer, wantErr: ErrNewerLogin,
			wantMsg:     "the older sign-in in {path} cannot be removed (stored login is from a newer emma-mcp); the new one was not kept",
			wantLoadErr: ErrNewerLogin,
		},
		{
			name: "keychain, newer file entry, keychain entry gone meanwhile", file: fileNewer, keyGone: true, wantErr: ErrNewerLogin,
			wantMsg:     "the older sign-in in {path} cannot be removed (stored login is from a newer emma-mcp); the new one was not kept",
			wantLoadErr: ErrNewerLogin,
		},
		{name: "keychain refuses", file: fileOld, keySaveErr: locked, wantErr: locked, wantMsg: locked.Error(), wantLoad: old},
		{
			name: "keychain refuses, over a keychain entry", file: fileOld, key: behind, keySaveErr: locked, wantErr: locked, wantMsg: locked.Error(),
			wantLoad: old, wantKey: behind,
		},
		{name: "keychain over the file entry and a keychain entry", file: fileOld, key: behind, wantLoad: s, wantKey: s, wantFileGone: true},
		{
			name: "keychain, file entry not removable, over a keychain entry", file: fileOld, key: behind, readOnly: true,
			wantMsg: "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ", wantEnd: "); the new one was not kept",
			wantLoad: old, wantKey: behind,
		},
		{
			name: "keychain, file entry not removable, nor the keychain's, over a keychain entry", file: fileOld, key: behind, readOnly: true,
			keyDeleteErr: locked, wantErr: locked,
			wantMsg:  "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ",
			wantEnd:  "), and the new one cannot be taken out of the keychain: " + locked.Error(),
			wantLoad: old, wantKey: s,
		},
		{
			name: "keychain, file entry not removable, over a keychain entry, another login meanwhile", file: fileOld, key: behind, readOnly: true,
			otherLogin: other,
			wantMsg:    "the older sign-in in {path} cannot be removed (cannot remove the sign-in file: ", wantEnd: "); the new one was not kept",
			wantLoad: old, wantKey: other,
		},
		{name: "no keychain over the file entry", file: fileOld, keySaveErr: noDBus, wantLoad: s, wantWarn: true},
		{
			name: "no keychain, file not writable", file: fileOld, keySaveErr: noDBus, readOnly: true, wantErr: ErrStoreUnavailable,
			wantMsg: "the keychain refused: no D-Bus, and cannot write the sign-in file: ", wantLoad: old,
		},
		{
			name: "no keychain, no file entry, not writable", file: fileNone, keySaveErr: noDBus, readOnly: true, wantErr: ErrStoreUnavailable,
			wantMsg: "the keychain refused: no D-Bus, and cannot write the sign-in file: ", wantLoadErr: ErrNotSignedIn,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.readOnly {
				unixOnly(t)
			}
			k := newKeyStore()
			if tc.key != (Session{}) {
				k.m[testIssuer] = tc.key
			}
			k.saveErr, k.deleteErr = tc.keySaveErr, tc.keyDeleteErr
			f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
			path, dir := f.Path(testIssuer), filepath.Dir(f.Path(testIssuer))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			switch tc.file {
			case fileOld:
				if err := f.Save(testIssuer, old); err != nil {
					t.Fatal(err)
				}
			case fileNewer:
				writeEntry(t, dir, testIssuer, `{"v":4,"issuer":"`+testIssuer+`"}`)
			}
			var keychain Keychain = k
			if tc.otherLogin != (Session{}) {
				keychain = &racingKeychain{Keychain: k, meanwhile: func() { _ = k.Save(testIssuer, tc.otherLogin) }}
			}
			if tc.keyGone {
				keychain = &goneKeychain{Keychain: k}
			}
			if tc.readOnly {
				keychain = &lockingKeychain{Keychain: keychain, dir: dir}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
			}
			var warn bytes.Buffer
			fb := NewFallbackStore(keychain, f, &warn)

			err := fb.Save(testIssuer, s)
			wantMsg := strings.ReplaceAll(tc.wantMsg, "{path}", path)
			switch {
			case tc.wantErr == nil && wantMsg == "":
				if err != nil {
					t.Errorf("Save = %v", err)
				}
			case err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || !strings.HasPrefix(err.Error(), wantMsg) ||
				!strings.HasSuffix(err.Error(), tc.wantEnd):
				t.Errorf("Save = %v, want %v, %q…%q", err, tc.wantErr, wantMsg, tc.wantEnd)
			}
			if got, err := fb.Load(testIssuer); got != tc.wantLoad || !errors.Is(err, tc.wantLoadErr) {
				t.Errorf("Load = %v, %v, want %v, %v", got, err, tc.wantLoad, tc.wantLoadErr)
			}
			if got, ok := k.get(testIssuer); got != tc.wantKey || ok != (tc.wantKey != Session{}) {
				t.Errorf("keychain holds %v (%v)", got, ok)
			}
			if _, err := os.Stat(path); tc.wantFileGone && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file login is still there: %v", err)
			}
			if want := map[bool]string{true: noFileWarning(path)}[tc.wantWarn]; warn.String() != want {
				t.Errorf("warned %q, want %q", warn.String(), want)
			}
		})
	}
}

// TestFallbackStore_SaveForeignKeychainEntry: a login whose file entry
// stays and whose keychain entry was replaced in between by one this
// binary cannot read (another emma-mcp, or a damaged entry) says that the
// new sign-in was not kept, and leaves that entry as it is.
func TestFallbackStore_SaveForeignKeychainEntry(t *testing.T) {
	unixOnly(t)
	old := Session{RefreshToken: "rf", SID: "file", Key: testKey}
	for _, tc := range []struct{ name, raw string }{
		{name: "unreadable", raw: "{not json"},
		{name: "newer", raw: `{"v":4,"sid":"new"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
			if err := f.Save(testIssuer, old); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(f.Path(testIssuer))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
			backend := &entryKeyring{}
			racing := &racingKeychain{Keychain: &KeyringStore{backend: backend, timeout: time.Second}, meanwhile: func() { backend.raw = tc.raw }}
			fb := NewFallbackStore(&lockingKeychain{Keychain: racing, dir: dir}, f, &bytes.Buffer{})

			err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "new", Key: testKey})
			if err == nil || !strings.HasSuffix(err.Error(), "); the new one was not kept") {
				t.Errorf("Save = %v", err)
			}
			if !backend.held || backend.raw != tc.raw {
				t.Errorf("keychain entry held %v, %q", backend.held, backend.raw)
			}
			if got, err := fb.Load(testIssuer); err != nil || got != old {
				t.Errorf("Load = %v, %v", got, err)
			}
		})
	}
}

// TestFallbackStore_SaveOverUnreadableKeychainEntry: a keychain entry this
// binary cannot read before the login cannot be put back, so a login whose
// file entry stays takes the new sign-in out of the keychain and says that
// it was not kept.
func TestFallbackStore_SaveOverUnreadableKeychainEntry(t *testing.T) {
	unixOnly(t)
	old := Session{RefreshToken: "rf", SID: "file", Key: testKey}
	f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
	if err := f.Save(testIssuer, old); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(f.Path(testIssuer))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	backend := &entryKeyring{raw: "{not json", held: true}
	fb := NewFallbackStore(&lockingKeychain{Keychain: &KeyringStore{backend: backend, timeout: time.Second}, dir: dir}, f, &bytes.Buffer{})

	err := fb.Save(testIssuer, Session{RefreshToken: "rk", SID: "new", Key: testKey})
	if err == nil || !strings.HasSuffix(err.Error(), "); the new one was not kept") {
		t.Errorf("Save = %v", err)
	}
	if backend.held {
		t.Errorf("keychain entry held %q", backend.raw)
	}
	if got, err := fb.Load(testIssuer); err != nil || got != old {
		t.Errorf("Load = %v, %v", got, err)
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
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	if err := f.Save(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey}); err != nil {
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
	if err := fb.Save(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); !errors.Is(err, ErrNewerLogin) {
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
	err := fb.Save(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey})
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
				if err := f.Save(testIssuer, Session{RefreshToken: "rf", SID: "file", Key: testKey}); err != nil {
					t.Fatal(err)
				}
			case fileNewer:
				writeEntry(t, dir, testIssuer, `{"v":4,"issuer":"`+testIssuer+`"}`)
			}
			if tc.file == fileIO {
				if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a test directory, made read-only and back
			}
			if tc.keyErr == nil {
				k.m[testIssuer] = Session{RefreshToken: "rk", SID: "keychain", Key: testKey}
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
	s := Session{RefreshToken: "r", SID: "s", Key: testKey}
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
	old := `{"v":1,"sid":"old","refresh_token":"r","dpop_key":"` + testKey.Encode() + `"}`
	if err := keyring.Set("emma-mcp", iss.URL(), old); err != nil {
		t.Fatal(err)
	}
	f := NewFileStoreIn(t.TempDir())
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	if err := f.Save(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey}); err != nil {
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
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	b := &stallingKeyring{stored: entryJSON(sid, rt), stall: make(chan struct{})}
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

// heldKeyring is a keychain backend holding one entry, raw, that it reads
// with getErr and writes with setErr: a keychain that can answer a read
// and then refuse the write.
type heldKeyring struct {
	raw            string
	getErr, setErr error
}

func (h *heldKeyring) Get(string, string) (string, error) { return h.raw, h.getErr }

func (h *heldKeyring) Set(_, _, raw string) error {
	if h.setErr != nil {
		return h.setErr
	}
	h.raw = raw
	return nil
}

func (h *heldKeyring) Delete(string, string) error { return h.getErr }

// TestFallbackStore_RefreshKeychainWrite is the refresh save of a
// keychain session whose write fails after the entry was read: a refusal
// that would mean "no keychain" on a read (an entry too big, a backend
// gone) is the keychain's error then, never ErrStoreUnavailable or
// ErrNotSignedIn, so the refresh keeps its token. Only a keychain that
// cannot be read at all, with no file entry, is ErrNotSignedIn; a file
// entry takes the save, whatever the keychain.
func TestFallbackStore_RefreshKeychainWrite(t *testing.T) {
	stored := Session{RefreshToken: "r1", SID: "s1", Key: testKey}
	raw := entryJSON("s1", "r1")
	readOnly := errors.New("read-only")
	for _, tc := range []struct {
		name           string
		fileEntry      bool
		getErr, setErr error
		want           error // errors.Is
		wantMsg        string
		wantFile       Session
	}{
		{name: "write too big", setErr: keyring.ErrSetDataTooBig, want: keyring.ErrSetDataTooBig,
			wantMsg: "the keychain refused: " + keyring.ErrSetDataTooBig.Error()},
		{name: "backend gone since the read", setErr: keyring.ErrUnsupportedPlatform, want: keyring.ErrUnsupportedPlatform,
			wantMsg: "the keychain refused: " + keyring.ErrUnsupportedPlatform.Error()},
		{name: "write refused", setErr: readOnly, want: readOnly, wantMsg: "the keychain refused: read-only"},
		{name: "no keychain to read", getErr: keyring.ErrUnsupportedPlatform, setErr: keyring.ErrUnsupportedPlatform,
			want: ErrNotSignedIn, wantMsg: ErrNotSignedIn.Error()},
		{name: "file entry", fileEntry: true, setErr: keyring.ErrSetDataTooBig, wantFile: Session{RefreshToken: "r2", SID: "s1", Key: testKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &heldKeyring{raw: raw, getErr: tc.getErr, setErr: tc.setErr}
			f := NewFileStoreIn(filepath.Join(t.TempDir(), "logins"))
			if tc.fileEntry {
				if err := f.Save(testIssuer, stored); err != nil {
					t.Fatal(err)
				}
			}
			var warn bytes.Buffer
			fb := NewFallbackStore(&KeyringStore{backend: h, timeout: time.Second}, f, &warn)
			err := fb.SaveIfSession(testIssuer, Session{RefreshToken: "r2", SID: "s1", Key: testKey})
			switch {
			case tc.want == nil:
				if err != nil {
					t.Errorf("SaveIfSession = %v", err)
				}
			case !errors.Is(err, tc.want) || err.Error() != tc.wantMsg:
				t.Errorf("SaveIfSession = %v, want %v, %q", err, tc.want, tc.wantMsg)
			case !errors.Is(tc.want, ErrNotSignedIn) && (errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrStoreUnavailable) || errors.Is(err, ErrOtherLogin)):
				t.Errorf("SaveIfSession = %v: read as no entry", err)
			}
			if h.raw != raw {
				t.Errorf("the keychain entry changed: %q", h.raw)
			}
			if got, _ := f.Load(testIssuer); got != tc.wantFile {
				t.Errorf("file holds %v, want %v", got, tc.wantFile)
			}
			if warn.Len() != 0 {
				t.Errorf("warned %q", warn.String())
			}
		})
	}
}

// TestUserTokens_KeychainWriteRefused: a renewal of a keychain login whose
// save is refused as too big serves its token and notes the save, as for
// any keychain that fails to save; the stored entry is kept.
func TestUserTokens_KeychainWriteRefused(t *testing.T) {
	iss := testutil.NewIssuer(t)
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	raw := entryJSON(sid, rt)
	h := &heldKeyring{raw: raw, setErr: keyring.ErrSetDataTooBig}
	var fileWarn, warn bytes.Buffer
	fb := NewFallbackStore(&KeyringStore{backend: h, timeout: time.Second}, NewFileStoreIn(filepath.Join(t.TempDir(), "logins")), &fileWarn)
	u := NewUserTokens(testRealm(iss), fb, &syncWriter{w: &warn})
	tok, err := u.Token(context.Background())
	if want := "emma-mcp: refreshed the login but could not save it: the keychain refused: " + keyring.ErrSetDataTooBig.Error() + "\n"; err != nil || tok == "" || warn.String() != want {
		t.Errorf("Token: %v, warned %q, want %q", err, warn.String(), want)
	}
	if h.raw != raw || fileWarn.Len() != 0 {
		t.Errorf("the keychain entry changed (%v) or the file was warned of: %q", h.raw != raw, fileWarn.String())
	}
}
