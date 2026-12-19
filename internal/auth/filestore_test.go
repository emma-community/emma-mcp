package auth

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
	"sync"
	"testing"
)

// fileOf is the file the store keeps the session of issuer in: the
// lowercase hex SHA-256 of the issuer URL, ".json".
func fileOf(dir, issuer string) string {
	sum := sha256.Sum256([]byte(issuer))
	return filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
}

// writeEntry puts raw in the file of issuer.
func writeEntry(t *testing.T, dir, issuer, raw string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileOf(dir, issuer), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unixOnly skips a test of file modes on Windows and as root (root reads
// any file).
func unixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes need a unix user other than root")
	}
}

// TestFileStore is AC5: the session of an issuer is one file in the
// directory, named by the SHA-256 of the issuer, holding only {v, sid,
// refresh_token, issuer}; the directory is 0700 and the file 0600; no
// temporary file is left; Delete removes it.
func TestFileStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "emma-mcp", "logins")
	f := NewFileStoreIn(dir)
	if f.Path(testIssuer) != fileOf(dir, testIssuer) {
		t.Fatalf("Path = %s, want %s", f.Path(testIssuer), fileOf(dir, testIssuer))
	}
	if err := f.SaveIfSession(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("SaveIfSession with no file: %v", err)
	}
	s := Session{RefreshToken: offlineToken(), SID: "sid-1", Key: testKey}
	if err := f.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Load(testIssuer); err != nil || got != s {
		t.Fatalf("Load = %v, %v", got, err)
	}
	raw, err := os.ReadFile(fileOf(dir, testIssuer))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 5 || fields["v"] != 3.0 || fields["sid"] != "sid-1" ||
		fields["refresh_token"] != s.RefreshToken || fields["dpop_key"] != testKey.Encode() || fields["issuer"] != testIssuer {
		t.Errorf("file fields %v", keys(fields))
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files in the directory, want 1", len(entries))
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode %v", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(fileOf(dir, testIssuer)); fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v", fi.Mode().Perm())
		}
	}
	if _, err := f.Load(testIssuer + "-other"); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Load of another issuer: %v", err)
	}
	if err := f.Delete(testIssuer); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fileOf(dir, testIssuer)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is still there: %v", err)
	}
	if _, err := f.Load(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Load after Delete: %v", err)
	}
	if err := f.Delete(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Delete of nothing: %v", err)
	}
}

// TestFileStore_Entries is R9 and R28: the file decodes like a keychain
// entry and must name its issuer; one of a newer version is ErrNewerLogin
// whatever its issuer says.
func TestFileStore_Entries(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	iss, key := fmt.Sprintf("%q", testIssuer), fmt.Sprintf("%q", testKey.Encode())
	for _, tc := range []struct {
		raw  string
		want error
	}{
		{"", ErrUnreadable},
		{"{\"v\":3,\"sid\":\"s\",\"refresh_tok", ErrUnreadable}, // half written
		{`not json`, ErrUnreadable},
		// Version 1 (a development build's, with a key) and version 2 (no
		// key) are never read: their user signs in again.
		{`{"v":1,"sid":"s","refresh_token":"r","dpop_key":` + key + `,"issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":2,"sid":"s","refresh_token":"r","issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":3,"refresh_token":"r","dpop_key":` + key + `,"issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":3,"sid":"s","dpop_key":` + key + `,"issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r","issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r","dpop_key":"AAAA","issuer":` + iss + `}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r","dpop_key":` + key + `}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r","dpop_key":` + key + `,"issuer":"https://other.example.test/auth/realms/emma"}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r","dpop_key":` + key + `,"issuer":7}`, ErrUnreadable},
		{`{"v":4,"sid":"s","refresh_token":"r","issuer":` + iss + `}`, ErrNewerLogin},
		{`{"v":4,"issuer":"https://other.example.test/auth/realms/emma"}`, ErrNewerLogin},
		{`{"v":3,"sid":"s","refresh_token":"r","dpop_key":` + key + `,"issuer":` + iss + `}`, nil},
	} {
		writeEntry(t, dir, testIssuer, tc.raw)
		if _, err := f.Load(testIssuer); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("Load(%s) = %v, want %v", tc.raw, err, tc.want)
		}
	}
}

// TestFileStore_NewerKept is R28: a file of a newer version is never
// overwritten or removed.
func TestFileStore_NewerKept(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	newer := `{"v":4,"sid":"s1","refresh_token":"r1","issuer":"` + testIssuer + `"}`
	writeEntry(t, dir, testIssuer, newer)
	for name, err := range map[string]error{
		"Save":          f.Save(testIssuer, Session{RefreshToken: "r2", SID: "s2", Key: testKey}),
		"SaveIfSession": f.SaveIfSession(testIssuer, Session{RefreshToken: "r2", SID: "s1", Key: testKey}),
		"Delete":        f.Delete(testIssuer),
	} {
		if !errors.Is(err, ErrNewerLogin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if raw, _ := os.ReadFile(fileOf(dir, testIssuer)); string(raw) != newer {
		t.Errorf("the newer file changed: %s", raw)
	}
}

// TestFileStore_UnreadableReplaced is R7/R9: a login overwrites an
// unreadable file and a logout removes it.
func TestFileStore_UnreadableReplaced(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	writeEntry(t, dir, testIssuer, "garbage")
	if err := f.Save(testIssuer, Session{RefreshToken: "r2", SID: "s2", Key: testKey}); err != nil {
		t.Fatalf("Save over unreadable: %v", err)
	}
	if s, err := f.Load(testIssuer); err != nil || s.SID != "s2" {
		t.Errorf("Load = %v, %v", s, err)
	}
	writeEntry(t, dir, testIssuer, "garbage")
	if err := f.SaveIfSession(testIssuer, Session{RefreshToken: "r3", SID: "s2", Key: testKey}); !errors.Is(err, ErrUnreadable) {
		t.Errorf("SaveIfSession over unreadable: %v", err)
	}
	if err := f.Delete(testIssuer); err != nil {
		t.Errorf("Delete unreadable: %v", err)
	}
	if _, err := os.Stat(fileOf(dir, testIssuer)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the unreadable file is still there: %v", err)
	}
}

// TestFileStore_SaveIfSession is R14: a refresh writes only over the file
// of its own session (sid).
func TestFileStore_SaveIfSession(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	if err := f.Save(testIssuer, Session{RefreshToken: "r1", SID: "s2", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	if err := f.SaveIfSession(testIssuer, Session{RefreshToken: "r9", SID: "s1", Key: testKey}); !errors.Is(err, ErrOtherLogin) {
		t.Errorf("other sid: %v", err)
	}
	if s, _ := f.Load(testIssuer); s.RefreshToken != "r1" {
		t.Error("written over another sign-in")
	}
	if err := f.SaveIfSession(testIssuer, Session{RefreshToken: "r2", SID: "s2", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	if s, _ := f.Load(testIssuer); s != (Session{RefreshToken: "r2", SID: "s2", Key: testKey}) {
		t.Errorf("Load = %v", s)
	}
}

// TestFileStore_TwoIssuers is R29: concurrent logins to two contours (and
// to one) keep every file whole: one file per issuer, no temporary file
// left.
func TestFileStore_TwoIssuers(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	issuers := []string{testIssuer, testIssuer + "-other"}
	var wg sync.WaitGroup
	for i, iss := range issuers {
		for n := range 20 {
			wg.Go(func() {
				if err := f.Save(iss, Session{RefreshToken: fmt.Sprintf("r%d-%d", i, n), SID: fmt.Sprintf("s%d", i), Key: testKey}); err != nil {
					t.Errorf("Save %d/%d: %v", i, n, err)
				}
			})
		}
	}
	wg.Wait()
	for i, iss := range issuers {
		s, err := f.Load(iss)
		if err != nil || s.SID != fmt.Sprintf("s%d", i) || !strings.HasPrefix(s.RefreshToken, fmt.Sprintf("r%d-", i)) {
			t.Errorf("Load %s = %v, %v", iss, s, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("%d files, want 2", len(entries))
	}
}

// configDirEnv points os.UserConfigDir at dir ("" leaves it unknown) on
// every OS.
func configDirEnv(t *testing.T, dir string) {
	t.Helper()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, dir)
	}
}

// TestNewFileStore: the files are in the user config directory, under
// emma-mcp/logins.
func TestNewFileStore(t *testing.T) {
	configDirEnv(t, t.TempDir())
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := NewFileStore().Path(testIssuer), fileOf(filepath.Join(cfg, "emma-mcp", "logins"), testIssuer); got != want {
		t.Errorf("Path = %s, want %s", got, want)
	}
}

// TestNewFileStore_NoConfigDir: with no user config directory (no HOME)
// the file holds nothing, so the keychain still answers; only a Save
// fails.
func TestNewFileStore_NoConfigDir(t *testing.T) {
	configDirEnv(t, "")
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("this OS has a config directory without HOME")
	}
	f := NewFileStore()
	if _, err := f.Load(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Load: %v", err)
	}
	if err := f.SaveIfSession(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("SaveIfSession: %v", err)
	}
	if err := f.Delete(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Delete: %v", err)
	}
	if err := f.Save(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); err == nil || errors.Is(err, ErrNotSignedIn) ||
		!strings.HasPrefix(err.Error(), "no user config directory for the sign-in file: ") {
		t.Errorf("Save: %v", err)
	}
	k := newKeyStore()
	k.m[testIssuer] = Session{RefreshToken: "r", SID: "s", Key: testKey}
	if s, err := NewFallbackStore(k, f, &strings.Builder{}).Load(testIssuer); err != nil || s.SID != "s" {
		t.Errorf("FallbackStore Load = %v, %v: the keychain login is hidden", s, err)
	}
}

// TestFileStore_IOErrors: a file or directory the user cannot read or
// write is an error of its own, not "not signed in" or "unreadable".
func TestFileStore_IOErrors(t *testing.T) {
	unixOnly(t)
	root := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.Walk(root, func(p string, _ os.FileInfo, _ error) error { return os.Chmod(p, 0o700) }) //nolint:gosec // a test directory, made read-only and back
	})
	s := Session{RefreshToken: "r", SID: "s", Key: testKey}

	locked := filepath.Join(root, "locked")
	f := NewFileStoreIn(locked)
	if err := f.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fileOf(locked, testIssuer), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Load(testIssuer); !errors.As(err, new(*FileReadError)) ||
		!strings.HasPrefix(err.Error(), "cannot read the stored sign-in ("+fileOf(locked, testIssuer)+"): ") ||
		errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrUnreadable) {
		t.Errorf("Load of a file it cannot read: %v", err)
	}

	parent := filepath.Join(root, "parent")
	if err := os.Mkdir(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := NewFileStoreIn(filepath.Join(parent, "logins")).Save(testIssuer, s); err == nil ||
		!strings.HasPrefix(err.Error(), "cannot create the sign-in directory: ") {
		t.Errorf("Save under a read-only parent: %v", err)
	}

	ro := filepath.Join(root, "ro")
	f = NewFileStoreIn(ro)
	if err := f.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil { //nolint:gosec // a test directory, made read-only and back
		t.Fatal(err)
	}
	if err := f.Save(testIssuer+"-other", s); err == nil || !strings.HasPrefix(err.Error(), "cannot write the sign-in file: ") {
		t.Errorf("Save in a read-only directory: %v", err)
	}
	if err := f.Delete(testIssuer); err == nil || !strings.HasPrefix(err.Error(), "cannot remove the sign-in file: ") {
		t.Errorf("Delete in a read-only directory: %v", err)
	}
	if _, err := f.Load(testIssuer); err != nil {
		t.Errorf("the file is gone: %v", err)
	}
}

// TestFileStore_Modes: the sign-in directory is closed to 0700 again when
// it was opened up, and a file replaced over a 0644 one is 0600 (Unix).
func TestFileStore_Modes(t *testing.T) {
	unixOnly(t)
	dir := filepath.Join(t.TempDir(), "logins")
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // a directory opened up on purpose
		t.Fatal(err)
	}
	f := NewFileStoreIn(dir)
	s := Session{RefreshToken: "r", SID: "s", Key: testKey}
	if err := f.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Errorf("directory %v, want 0700", di.Mode().Perm())
	}
	if err := os.Chmod(f.Path(testIssuer), 0o644); err != nil { //nolint:gosec // a file opened up on purpose
		t.Fatal(err)
	}
	if err := f.Save(testIssuer, Session{RefreshToken: "r2", SID: "s2", Key: testKey}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(f.Path(testIssuer)); fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v, want 0600", fi.Mode().Perm())
	}
}

// TestFileStore_FailedWriteLeavesNoTemp: a write whose rename fails (a
// directory in place of the file) leaves no temporary file behind.
func TestFileStore_FailedWriteLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	if err := os.MkdirAll(filepath.Join(f.Path(testIssuer), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.write(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}); err == nil ||
		!strings.HasPrefix(err.Error(), "cannot write the sign-in file: ") {
		t.Errorf("write: %v", err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, ".login-*.tmp")); len(tmp) != 0 {
		t.Errorf("left behind: %v", tmp)
	}
}
