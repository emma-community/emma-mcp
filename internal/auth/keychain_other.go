//go:build !((dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd) && !windows

package auth

// thisKeychain: go-keyring uses the macOS Keychain here, or has no backend
// at all.
const thisKeychain = otherKeychain
