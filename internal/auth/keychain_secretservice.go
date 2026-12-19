//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package auth

// thisKeychain: go-keyring uses the Secret Service over D-Bus here.
const thisKeychain = secretServiceKeychain
