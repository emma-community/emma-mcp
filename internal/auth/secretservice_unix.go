//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package auth

// secretService: go-keyring uses the Secret Service over D-Bus here.
const secretService = true
