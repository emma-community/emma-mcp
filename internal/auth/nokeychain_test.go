package auth

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"
)

// brokenKeyring is a keychain backend whose calls fail with err; setErr,
// when set, fails Set only, and Get then finds no entry.
type brokenKeyring struct {
	err, setErr error
}

func (b *brokenKeyring) Get(string, string) (string, error) {
	if b.err == nil {
		return "", keyring.ErrNotFound
	}
	return "", b.err
}

func (b *brokenKeyring) Set(string, string, string) error {
	if b.setErr != nil {
		return b.setErr
	}
	return b.err
}

func (b *brokenKeyring) Delete(string, string) error { return b.err }

// The errors of a Linux machine with no Secret Service (go-keyring through
// godbus) and of one whose Secret Service is there but locked.
var (
	// go-keyring returns this dbus.Error by value (seen on Debian with a
	// session bus and no Secret Service, see U3b-linux-probe.log).
	serviceUnknown = dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown",
		Body: []any{"The name org.freedesktop.secrets was not provided by any .service files"}}
	errNoUnlock = errors.New("failed to unlock correct collection '/org/freedesktop/secrets/aliases/default'")
)

// TestNoKeychain: only "there is no keychain to use" is ErrStoreUnavailable:
// no backend (go-keyring's unsupported platform; on a Secret Service
// platform no D-Bus session or no Secret Service on it) or an entry too big
// for the platform. A locked keychain, a pending prompt or any other
// refusal is not. The D-Bus and process errors count on a Secret Service
// platform only: on macOS go-keyring runs /usr/bin/security, whose exit is
// a real keychain answer. With the Windows Credential Manager, a logon
// session with no credential store (ERROR_NO_SUCH_LOGON_SESSION) is no
// keychain too.
func TestNoKeychain(t *testing.T) {
	for _, tt := range []struct {
		name          string
		err           error
		secretService bool // the answer on a Secret Service platform
		windows       bool // the answer with the Windows Credential Manager
		elsewhere     bool // the answer on macOS and the rest
	}{
		{name: "unsupported platform", err: keyring.ErrUnsupportedPlatform, secretService: true, windows: true, elsewhere: true},
		{name: "entry too big", err: fmt.Errorf("set: %w", keyring.ErrSetDataTooBig), secretService: true, windows: true, elsewhere: true},
		{name: "no logon session", err: errNoLogonSession, windows: true},
		{name: "no logon session, wrapped", err: fmt.Errorf("write: %w", syscall.Errno(1312)), windows: true},
		{name: "credential access denied", err: syscall.Errno(5)},
		{name: "no Secret Service", err: serviceUnknown, secretService: true},
		{name: "no Secret Service, wrapped", err: fmt.Errorf("open: %w", serviceUnknown), secretService: true},
		{name: "no Secret Service, pointer", err: dbus.NewError(serviceUnknown.Name, serviceUnknown.Body), secretService: true},
		{name: "name has no owner", err: dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, secretService: true},
		{name: "activation failed", err: dbus.NewError("org.freedesktop.DBus.Error.Spawn.ChildExited", nil), secretService: true},
		{name: "no dbus-launch", err: &exec.Error{Name: "dbus-launch", Err: exec.ErrNotFound}, secretService: true},
		{name: "dbus-launch failed", err: &exec.ExitError{}, secretService: true},
		{name: "no bus socket", err: &net.OpError{Op: "dial", Net: "unix", Err: syscall.ENOENT}, secretService: true},
		{name: "bus dropped the call", err: &net.OpError{Op: "write", Net: "unix", Err: syscall.EPIPE}},
		{name: "bus reset", err: fmt.Errorf("call: %w", &net.OpError{Op: "read", Net: "unix", Err: syscall.ECONNRESET})},
		{name: "no session bus address", err: errors.New("dbus: couldn't determine address of session bus"), secretService: true},
		{name: "invalid bus address", err: errors.New("dbus: invalid bus address (no transport)"), secretService: true},
		{name: "bus authentication", err: errors.New("dbus: authentication failed"), secretService: true},
		{name: "locked collection", err: errNoUnlock},
		{name: "no collection", err: errors.New("path not found")},
		{name: "locked item", err: dbus.NewError("org.freedesktop.Secret.Error.IsLocked", []any{"locked"})},
		{name: "no reply", err: dbus.NewError("org.freedesktop.DBus.Error.NoReply", []any{"Did not receive a reply"})},
		{name: "prompt dismissed", err: errors.New("prompt dismissed")},
		{name: "security exit", err: errors.New("exit status 51")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := noKeychainOn(tt.err, secretServiceKeychain); got != tt.secretService {
				t.Errorf("on a Secret Service platform: %v, want %v", got, tt.secretService)
			}
			if got := noKeychainOn(tt.err, credentialManager); got != tt.windows {
				t.Errorf("with the Windows Credential Manager: %v, want %v", got, tt.windows)
			}
			if got := noKeychainOn(tt.err, otherKeychain); got != tt.elsewhere {
				t.Errorf("elsewhere: %v, want %v", got, tt.elsewhere)
			}
			if noKeychain(tt.err) != noKeychainOn(tt.err, thisKeychain) {
				t.Error("noKeychain does not follow the platform")
			}
		})
	}
}

// TestKeyringStore_Unavailable: through the KeyringStore, no keychain is
// ErrStoreUnavailable; a timeout and any other refusal keep today's error,
// which is not; a missing entry is ErrNotSignedIn. The messages are the
// ones of before.
func TestKeyringStore_Unavailable(t *testing.T) {
	missing := keyring.ErrUnsupportedPlatform
	switch thisKeychain {
	case secretServiceKeychain:
		missing = serviceUnknown
	case credentialManager:
		missing = errNoLogonSession
	}
	s := Session{RefreshToken: "r", SID: "s", Key: testKey}
	load := func(k *KeyringStore) error { _, err := k.Load(testIssuer); return err }
	save := func(k *KeyringStore) error { return k.Save(testIssuer, s) }
	for _, tt := range []struct {
		name        string
		backend     keyringBackend
		op          func(*KeyringStore) error
		want        string
		unavailable bool
	}{
		{name: "no keychain on this platform", backend: &brokenKeyring{err: missing}, op: load,
			want: "the keychain refused: " + missing.Error(), unavailable: true},
		{name: "entry too big", backend: &brokenKeyring{setErr: keyring.ErrSetDataTooBig}, op: save,
			want: "the keychain refused: " + keyring.ErrSetDataTooBig.Error(), unavailable: true},
		{name: "locked collection", backend: &brokenKeyring{err: errNoUnlock}, op: load,
			want: "the keychain refused: " + errNoUnlock.Error()},
		{name: "no answer", backend: &slowKeyring{delay: time.Second}, op: load,
			want: "the keychain gave no answer in 20ms (locked?)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.op(&KeyringStore{backend: tt.backend, timeout: 20 * time.Millisecond})
			if err == nil || err.Error() != tt.want || errors.Is(err, ErrStoreUnavailable) != tt.unavailable || errors.Is(err, ErrNotSignedIn) {
				t.Errorf("error %v, want %q, unavailable %v", err, tt.want, tt.unavailable)
			}
		})
	}
	if err := load(&KeyringStore{backend: &brokenKeyring{}, timeout: time.Second}); !errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrStoreUnavailable) {
		t.Errorf("no entry: %v", err)
	}
}

// TestFallbackStore_LockedKeychain: a keychain that is there but locked
// (no answer in time, or a refusal) is never a reason to write the
// plain-text file: Save, Load and Delete answer its error, nothing is
// written and nothing is warned. So logout never says "Not signed in"
// while a sign-in stays in the keychain.
func TestFallbackStore_LockedKeychain(t *testing.T) {
	for _, tt := range []struct {
		name    string
		backend keyringBackend
		want    string
	}{
		{name: "no answer", backend: &slowKeyring{delay: time.Second}, want: "the keychain gave no answer in 50ms (locked?)"},
		{name: "refused", backend: &brokenKeyring{err: errNoUnlock}, want: "the keychain refused: " + errNoUnlock.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := NewFileStoreIn(t.TempDir())
			var warn bytes.Buffer
			fb := NewFallbackStore(&KeyringStore{backend: tt.backend, timeout: 50 * time.Millisecond}, f, &warn)
			check := func(op string, err error) {
				t.Helper()
				if err == nil || err.Error() != tt.want || errors.Is(err, ErrStoreUnavailable) || errors.Is(err, ErrNotSignedIn) {
					t.Errorf("%s: %v, want %q", op, err, tt.want)
				}
			}
			check("Save", fb.Save(testIssuer, Session{RefreshToken: "r", SID: "s", Key: testKey}))
			_, err := fb.Load(testIssuer)
			check("Load", err)
			check("Delete", fb.Delete(testIssuer))
			if _, err := os.Stat(f.Path(testIssuer)); !errors.Is(err, os.ErrNotExist) || warn.Len() != 0 {
				t.Errorf("file %v, warning %q", err, warn.String())
			}
		})
	}
}

// TestFileStore_ReadError: a sign-in file that cannot be read (here a
// directory in its place, on every OS and as root too) is a FileReadError
// that names the file and says to remove it by hand, not "not signed in"
// or "unreadable".
func TestFileStore_ReadError(t *testing.T) {
	dir := t.TempDir()
	f := NewFileStoreIn(dir)
	if err := os.Mkdir(f.Path(testIssuer), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := f.Load(testIssuer)
	var rerr *FileReadError
	if !errors.As(err, &rerr) || rerr.Path != f.Path(testIssuer) || rerr.Err == nil ||
		!strings.HasPrefix(err.Error(), "cannot read the stored sign-in ("+f.Path(testIssuer)+"): ") ||
		!strings.HasSuffix(err.Error(), "; remove "+f.Path(testIssuer)+" by hand") ||
		!errors.Is(err, rerr.Err) || errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrUnreadable) {
		t.Errorf("Load: %v", err)
	}
}

// TestLoginsDir: the sign-in files are in <UserConfigDir>/emma-mcp/logins,
// where NewFileStore keeps them; with no user config directory it is an
// error.
func TestLoginsDir(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, home)
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := LoginsDir()
	if want := cfg + string(os.PathSeparator) + "emma-mcp" + string(os.PathSeparator) + "logins"; err != nil || dir != want {
		t.Errorf("LoginsDir = %q, %v, want %q", dir, err, want)
	}
	if got := NewFileStore().Path(testIssuer); !strings.HasPrefix(got, dir+string(os.PathSeparator)) {
		t.Errorf("NewFileStore keeps %s outside %s", got, dir)
	}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "home"} {
		t.Setenv(k, "")
	}
	if dir, err := LoginsDir(); err == nil {
		t.Errorf("LoginsDir with no config directory = %q", dir)
	}
}
