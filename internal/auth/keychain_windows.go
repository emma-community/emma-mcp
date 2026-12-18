//go:build windows

package auth

// thisKeychain: go-keyring uses the Windows Credential Manager here.
const thisKeychain = credentialManager
