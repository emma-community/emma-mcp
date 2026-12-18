package auth

import (
	"errors"
	"net"
	"os/exec"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"
)

// noKeychain tells whether err, an error of the system keychain, means
// that there is no keychain to use on this machine, so a login may go to
// the file: go-keyring has no backend here, or the entry is too big for
// it. A locked keychain, a pending prompt and any other refusal are not.
func noKeychain(err error) bool { return noKeychainOn(err, secretService) }

// noKeychainOn is noKeychain on a platform where go-keyring uses the
// Secret Service over D-Bus (secretService) or not.
func noKeychainOn(err error, secretService bool) bool {
	if errors.Is(err, keyring.ErrUnsupportedPlatform) || errors.Is(err, keyring.ErrSetDataTooBig) {
		return true
	}
	return secretService && secretServiceMissing(err)
}

// The D-Bus errors of a bus with no Secret Service on it: nothing owns or
// can start org.freedesktop.secrets.
const (
	dbusServiceUnknown = "org.freedesktop.DBus.Error.ServiceUnknown"
	dbusNameHasNoOwner = "org.freedesktop.DBus.Error.NameHasNoOwner"
	dbusSpawnPrefix    = "org.freedesktop.DBus.Error.Spawn."
)

// sessionBusErrors are the starts of godbus's own errors (no type of
// their own) when there is no D-Bus session to talk to: no address, a bad
// one, or a bus that does not accept the user.
var sessionBusErrors = []string{
	"dbus: couldn't determine address of session bus",
	"dbus: invalid bus address",
	"dbus: authentication",
}

// secretServiceMissing tells whether err, from go-keyring on a Secret
// Service platform, means there is no D-Bus session (no address, no
// socket, no dbus-launch) or no Secret Service on it. A Secret Service
// that answers, a locked one included, is not missing.
func secretServiceMissing(err error) bool {
	var ptr *dbus.Error
	var val dbus.Error
	switch {
	case errors.As(err, &ptr):
		return missingService(ptr.Name)
	case errors.As(err, &val):
		return missingService(val.Name)
	}
	var execErr *exec.Error
	var exitErr *exec.ExitError
	var opErr *net.OpError
	if errors.As(err, &execErr) || errors.As(err, &exitErr) || errors.As(err, &opErr) {
		return true
	}
	for _, prefix := range sessionBusErrors {
		if strings.HasPrefix(err.Error(), prefix) {
			return true
		}
	}
	return false
}

// missingService tells whether a D-Bus error name says the Secret Service
// is not on the bus.
func missingService(name string) bool {
	return name == dbusServiceUnknown || name == dbusNameHasNoOwner || strings.HasPrefix(name, dbusSpawnPrefix)
}
