//go:build !((dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd)

package auth

// secretService: go-keyring does not use the Secret Service here (macOS
// Keychain, Windows Credential Manager, or no keychain at all).
const secretService = false
