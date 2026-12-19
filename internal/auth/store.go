package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/emma-community/emma-mcp/internal/oauth"
)

// Session is the stored login of one issuer (local mode): the refresh
// token of a user's sign-in, the id (sid) of its Keycloak session and the
// DPoP key the issuer bound the refresh token to. It is what survives a
// restart; the access token lives in memory only. The refresh token and the
// key are never printed: [Session.String] and the %v verbs show the sid
// only.
type Session struct {
	RefreshToken string
	SID          string
	Key          oauth.Key
}

// String shows the session without its refresh token.
func (s Session) String() string { return "session " + s.SID }

// GoString shows the session without its refresh token, for %#v.
func (s Session) GoString() string { return s.String() }

// The errors of a [Store] that a caller tells apart.
var (
	// ErrNotSignedIn: no login is stored for the issuer.
	ErrNotSignedIn = errors.New("not signed in")
	// ErrUnreadable: the stored entry is not one this binary wrote.
	ErrUnreadable = errors.New("stored login unreadable")
	// ErrNewerLogin: the stored entry has a format version above this
	// binary's; it is never overwritten or deleted.
	ErrNewerLogin = errors.New("stored login is from a newer emma-mcp")
	// ErrOtherLogin: the stored entry is another sign-in (another sid) than
	// the one a refresh would save over.
	ErrOtherLogin = errors.New("the stored login is another sign-in")
	// ErrStoreUnavailable: there is no system keychain to use on this
	// machine: no backend (no D-Bus session or no Secret Service on Linux,
	// a Windows logon session with no credential store, an OS go-keyring
	// does not support) or an entry too big for it. A
	// locked keychain, one that does not answer and any other refusal are
	// not.
	ErrStoreUnavailable = errors.New("the system keychain is not available")
)

// StoreHint adds to err, an error of a [Store] for the login to contour,
// what the user can do about it.
func StoreHint(err error, contour string) error {
	switch {
	case errors.Is(err, ErrUnreadable):
		return fmt.Errorf("%w: run `emma-mcp login --contour %s`", err, contour)
	case errors.Is(err, ErrNewerLogin):
		return fmt.Errorf("%w: update emma-mcp to use the login of contour %s", err, contour)
	}
	return err
}

// Store keeps one [Session] per issuer URL.
type Store interface {
	// Load returns the session of issuer: [ErrNotSignedIn], [ErrUnreadable]
	// or [ErrNewerLogin] when there is none it can use, another error when
	// the store does not answer.
	Load(issuer string) (Session, error)
	// Save stores s as the session of issuer, in place of any other (a
	// login).
	Save(issuer string, s Session) error
	// SaveIfSession stores s only over the entry of the same session (sid
	// s.SID; a refresh): [ErrNotSignedIn] when there is no entry (a
	// logout), [ErrOtherLogin] when it holds another sid (a new login),
	// the error of reading it otherwise. Nothing is written then.
	SaveIfSession(issuer string, s Session) error
	// Delete removes the session of issuer; [ErrNotSignedIn] when there is
	// none.
	Delete(issuer string) error
	// Sessions returns every session of issuer the store holds and can
	// read, for a logout or a login to revoke each one: more than one
	// when the store keeps entries in two places. An unreadable entry or
	// a store that does not answer contributes none.
	Sessions(issuer string) []Session
}

// Keychain is the [Store] of the system keychain as a [FallbackStore]
// uses it: a login that cannot be kept is taken out again only while the
// entry is that login, so that a newer login saved in between is left as
// it is.
type Keychain interface {
	Store
	// DeleteIfSession removes the session of issuer only when it is s (the
	// same sid and refresh token): [ErrNotSignedIn] when there is none,
	// [ErrOtherLogin] when it is another sign-in, the error of reading it
	// otherwise. Nothing is deleted then.
	DeleteIfSession(issuer string, s Session) error
	// ReplaceIfSession stores prev in place of the session of issuer only
	// when it is s, with the answers of DeleteIfSession: it puts back the
	// sign-in s replaced. Nothing is written then.
	ReplaceIfSession(issuer string, s, prev Session) error
}

// sessionOf is s as the sessions of a store that answered err: none unless
// it read one.
func sessionOf(s Session, err error) []Session {
	if err != nil {
		return nil
	}
	return []Session{s}
}

// keyringService is the service name of the keychain entries; the account
// is the issuer URL.
const keyringService = "emma-mcp"

// entryVersion is the format version of the entries this binary writes:
// version 3 holds the DPoP key. Version 1 (development builds, with a key)
// and version 2 (no key: the local login sent no DPoP proofs then) are
// unreadable, and the user signs in again.
const entryVersion = 3

// keyringTimeout bounds every keychain operation: a locked or absent
// keychain must not hang the server.
const keyringTimeout = 3 * time.Second

// entry is the stored form of a [Session]: nothing else is stored. DPoPKey
// is [oauth.Key.Encode]'s.
type entry struct {
	V            int    `json:"v"`
	SID          string `json:"sid"`
	RefreshToken string `json:"refresh_token"`
	DPoPKey      string `json:"dpop_key"`
}

// entryOf is the stored form of s, in the keychain and in a file alike.
func entryOf(s Session) entry {
	return entry{V: entryVersion, SID: s.SID, RefreshToken: s.RefreshToken, DPoPKey: s.Key.Encode()}
}

// keyringBackend is the system keychain as [KeyringStore] uses it.
type keyringBackend interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

// systemKeyring is the keychain of the OS through go-keyring: the macOS
// Keychain, the Secret Service on Linux, the Credential Manager on Windows.
type systemKeyring struct{}

func (systemKeyring) Get(service, user string) (string, error) { return keyring.Get(service, user) }
func (systemKeyring) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}
func (systemKeyring) Delete(service, user string) error { return keyring.Delete(service, user) }

// KeyringStore is the [Store] in the system keychain: one entry per issuer
// under the service "emma-mcp", holding {v, sid, refresh_token, dpop_key}
// as JSON.
type KeyringStore struct {
	backend keyringBackend
	timeout time.Duration
}

// NewKeyringStore returns the store in the system keychain.
func NewKeyringStore() *KeyringStore {
	return &KeyringStore{backend: systemKeyring{}, timeout: keyringTimeout}
}

// Load reads the session of issuer.
func (k *KeyringStore) Load(issuer string) (Session, error) {
	return k.read(issuer)
}

// Save writes s as the session of issuer. An entry of a newer format is
// left as it is ([ErrNewerLogin]); an unreadable one is replaced.
func (k *KeyringStore) Save(issuer string, s Session) error {
	if _, err := k.read(issuer); err != nil && !errors.Is(err, ErrNotSignedIn) && !errors.Is(err, ErrUnreadable) {
		return err
	}
	return k.write(issuer, s)
}

// SaveIfSession writes s as the session of issuer when the entry holds the
// same session (sid). The keychain has no compare-and-set: a write by
// another process between the read and the write here is not seen. A
// write that fails after the entry was read is never
// [ErrStoreUnavailable]: the keychain answered, so its refusal (an entry
// too big, a D-Bus session gone since the read) is a failure of its own,
// with the same message, not "no keychain, so no entry".
func (k *KeyringStore) SaveIfSession(issuer string, s Session) error {
	stored, err := k.read(issuer)
	if err != nil {
		return err
	}
	if stored.SID != s.SID {
		return ErrOtherLogin
	}
	err = k.write(issuer, s)
	var none *noKeychainError
	if errors.As(err, &none) {
		return fmt.Errorf("the keychain refused: %w", none.cause)
	}
	return err
}

// Sessions is the one session of issuer the keychain holds, if readable.
func (k *KeyringStore) Sessions(issuer string) []Session {
	return sessionOf(k.Load(issuer))
}

// write stores s as the entry of issuer.
func (k *KeyringStore) write(issuer string, s Session) error {
	// Strings and an int: Marshal never fails. The refresh token and its key
	// are what the entry is for; they go to the keychain only.
	b, _ := json.Marshal(entryOf(s)) //nolint:gosec // G117, see above
	return k.within(func() error { return k.backend.Set(keyringService, issuer, string(b)) })
}

// DeleteIfSession removes the session of issuer only when the entry holds
// s itself, its sid and its refresh token: [ErrNotSignedIn] when there is
// no entry, [ErrOtherLogin] when it holds another sign-in (a newer login,
// in another SSO session or in the same one), the error of reading it
// otherwise, an unreadable entry ([ErrUnreadable]) included, since it is
// not provably s. Nothing is deleted then. The keychain has no
// compare-and-set: a write by another process between the read and the
// delete here is not seen.
func (k *KeyringStore) DeleteIfSession(issuer string, s Session) error {
	if err := k.holds(issuer, s); err != nil {
		return err
	}
	return k.within(func() error { return k.backend.Delete(keyringService, issuer) })
}

// ReplaceIfSession writes prev as the session of issuer only when the
// entry holds s itself, with the answers of DeleteIfSession and the same
// lack of compare-and-set.
func (k *KeyringStore) ReplaceIfSession(issuer string, s, prev Session) error {
	if err := k.holds(issuer, s); err != nil {
		return err
	}
	return k.write(issuer, prev)
}

// holds is nil when the entry of issuer is s itself, its sid and its
// refresh token; [ErrOtherLogin] when it is another sign-in, the error of
// reading it otherwise.
func (k *KeyringStore) holds(issuer string, s Session) error {
	stored, err := k.read(issuer)
	if err != nil {
		return err
	}
	if stored != s {
		return ErrOtherLogin
	}
	return nil
}

// Delete removes the session of issuer, an unreadable one included. An
// entry of a newer format is left as it is ([ErrNewerLogin]).
func (k *KeyringStore) Delete(issuer string) error {
	if _, err := k.read(issuer); err != nil && !errors.Is(err, ErrUnreadable) {
		return err
	}
	return k.within(func() error { return k.backend.Delete(keyringService, issuer) })
}

// read reads and decodes the entry of issuer.
func (k *KeyringStore) read(issuer string) (Session, error) {
	var raw string
	err := k.within(func() error {
		var err error
		raw, err = k.backend.Get(keyringService, issuer)
		return err
	})
	if err != nil {
		return Session{}, err
	}
	return decodeEntry(raw)
}

// decodeEntry decodes a stored entry; one with no version, sid, refresh
// token or DPoP key, or a key that does not parse, is unreadable.
func decodeEntry(raw string) (Session, error) {
	var e entry
	if json.Unmarshal([]byte(raw), &e) != nil {
		return Session{}, ErrUnreadable
	}
	if e.V > entryVersion {
		return Session{}, ErrNewerLogin
	}
	if e.V < entryVersion || e.SID == "" || e.RefreshToken == "" {
		return Session{}, ErrUnreadable
	}
	key, err := oauth.ParseKey(e.DPoPKey)
	if err != nil {
		return Session{}, ErrUnreadable
	}
	return Session{RefreshToken: e.RefreshToken, SID: e.SID, Key: key}, nil
}

// within runs op on the keychain, waiting at most the store's timeout; a
// missing entry is [ErrNotSignedIn], no keychain to use
// [ErrStoreUnavailable]. A timeout (a locked keychain, a pending prompt)
// and any other failure are errors of their own. After a timeout op still
// runs to its end in the background; its result is dropped.
func (k *KeyringStore) within(op func() error) error {
	done := make(chan error, 1)
	go func() { done <- op() }()
	timer := time.NewTimer(k.timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		switch {
		case err == nil:
			return nil
		case errors.Is(err, keyring.ErrNotFound):
			return ErrNotSignedIn
		case noKeychain(err):
			return &noKeychainError{cause: err}
		}
		return fmt.Errorf("the keychain refused: %w", err)
	case <-timer.C:
		return fmt.Errorf("the keychain gave no answer in %s (locked?)", k.timeout)
	}
}

// noKeychainError is a keychain error that means there is no keychain to
// use: it is [ErrStoreUnavailable] and its cause, with the message of any
// refusal.
type noKeychainError struct {
	cause error
}

func (e *noKeychainError) Error() string        { return "the keychain refused: " + e.cause.Error() }
func (e *noKeychainError) Unwrap() error        { return e.cause }
func (e *noKeychainError) Is(target error) bool { return target == ErrStoreUnavailable }
