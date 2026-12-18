package auth

import (
	"errors"
	"fmt"
	"io"
	"sync"
)

// FallbackStore is the [Store] of the local login on every OS: the system
// keychain, and a [FileStore] where there is no keychain, like gh and
// gcloud. One rule routes a session: when the file holds an entry for the
// issuer (any answer but [ErrNotSignedIn]), Load and SaveIfSession use the
// file, else the keychain, whose errors stay its own, but for no keychain
// at all ([ErrStoreUnavailable]): with no file entry either, nothing is
// stored, [ErrNotSignedIn]. A login (Save) goes to the keychain, then
// removes the file entry, and fails when it cannot, putting back what the
// keychain held before (only over it: a newer login saved there in between
// stays); only a keychain that is not available sends it to
// the file, with one warning. So a file entry is always the newer login of
// a login that succeeded, and a failed login leaves the store as it was,
// unless a keychain write that timed out still lands later.
// Both stores can hold a session at once (a login with no D-Bus on a
// desktop that has a keychain), and only the file's is used while it is
// there. [FallbackStore.Sessions] lists every readable one, so that a
// login and a logout revoke each on the issuer, not only the one Load
// returns. A logout where the keychain is not available removes the file
// entry only: the keychain sign-in is not seen, so it stays live until a
// logout where the keychain answers.
type FallbackStore struct {
	keyring Keychain
	file    *FileStore
	warn    io.Writer
	once    sync.Once
}

// NewFallbackStore returns the store in keyring, falling back to file; the
// warning of a login kept in the file goes to warn.
func NewFallbackStore(keyring Keychain, file *FileStore, warn io.Writer) *FallbackStore {
	return &FallbackStore{keyring: keyring, file: file, warn: warn}
}

// Load reads the session of issuer from the file when it holds one, else
// from the keychain.
func (f *FallbackStore) Load(issuer string) (Session, error) {
	s, err := f.file.Load(issuer)
	if !errors.Is(err, ErrNotSignedIn) {
		return s, err
	}
	s, err = f.keyring.Load(issuer)
	return s, nothingWithoutKeychain(err)
}

// SaveIfSession saves a refresh where its session was loaded from: the
// file when it holds an entry, else the keychain. A keychain that fails
// here is its error; the refresh never falls through to the file. With
// neither (a logout ran) it is [ErrNotSignedIn].
func (f *FallbackStore) SaveIfSession(issuer string, s Session) error {
	if err := f.file.SaveIfSession(issuer, s); !errors.Is(err, ErrNotSignedIn) {
		return err
	}
	return nothingWithoutKeychain(f.keyring.SaveIfSession(issuer, s))
}

// nothingWithoutKeychain is err, the keychain's answer when the file holds
// no entry, with no keychain at all read as no entry there either.
func nothingWithoutKeychain(err error) error {
	if errors.Is(err, ErrStoreUnavailable) {
		return ErrNotSignedIn
	}
	return err
}

// Save stores a login in the keychain, then removes the older one of the
// file, which Load would read first: a file entry it cannot remove fails
// the login, and the keychain gets back the entry it held before the new
// one, or loses the new one when it held none, so the store is as it was;
// a keychain that cannot do that either is named in the error too, and the
// new one may then stay behind the file entry until the next login. An
// entry that could not be read before is not put back: the new one is
// removed. A newer login (another process) that replaced the new one in
// the keychain in between is left as it is. A keychain
// that refuses fails the login with the file untouched. With no keychain
// it writes the file, which replaces the older entry only once the new one
// is complete (a rename), so a failed write keeps it; and warns, once per
// store. No failure loses the sign-in Load returned before.
func (f *FallbackStore) Save(issuer string, s Session) error {
	takeBack := func() error { return f.keyring.DeleteIfSession(issuer, s) }
	if prev, err := f.keyring.Load(issuer); err == nil {
		takeBack = func() error { return f.keyring.ReplaceIfSession(issuer, s, prev) }
	}
	kerr := f.keyring.Save(issuer, s)
	switch {
	case kerr == nil:
		return f.dropFileLogin(issuer, takeBack)
	case !errors.Is(kerr, ErrStoreUnavailable):
		return kerr
	}
	if err := f.file.Save(issuer, s); err != nil {
		return fmt.Errorf("%w, and %w", kerr, err)
	}
	f.once.Do(func() {
		_, _ = fmt.Fprintf(f.warn, "emma-mcp: the system keychain is not available (%v): the sign-in is stored unencrypted in %s, readable only by your user\n",
			kerr, f.file.Path(issuer))
	})
	return nil
}

// dropFileLogin removes the file entry of issuer once a login is in the
// keychain. When the entry stays, takeBack takes the login out of the
// keychain again, only while the keychain entry is that login: a newer
// login that replaced it there in between, or an entry this binary cannot
// read, is left as it is. The error says whether the login is still kept.
func (f *FallbackStore) dropFileLogin(issuer string, takeBack func() error) error {
	ferr := f.file.Delete(issuer)
	if ferr == nil || errors.Is(ferr, ErrNotSignedIn) {
		return nil
	}
	path := f.file.Path(issuer)
	if kerr := takeBack(); !notKept(kerr) {
		return fmt.Errorf("the older sign-in in %s cannot be removed (%w), and the new one cannot be taken out of the keychain: %w", path, ferr, kerr)
	}
	return fmt.Errorf("the older sign-in in %s cannot be removed (%w); the new one was not kept", path, ferr)
}

// notKept reports whether err, the keychain's answer to taking a login out
// again, means the login is no longer there: taken out, or no entry, or
// an entry that is not it (another sign-in, or one this binary cannot read
// and so did not just write).
func notKept(err error) bool {
	return err == nil || errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrOtherLogin) ||
		errors.Is(err, ErrUnreadable) || errors.Is(err, ErrNewerLogin)
}

// Sessions returns the session of the file and the one of the keychain, each
// when it can be read. Load shows only the file's when there is one, and
// nothing of the keychain's when the file entry is unreadable; a logout and
// a login revoke every one listed here.
func (f *FallbackStore) Sessions(issuer string) []Session {
	return append(f.file.Sessions(issuer), f.keyring.Sessions(issuer)...)
}

// Delete removes the session of issuer from both stores. A keychain that
// is not available does not fail it when the file answered; it is
// [ErrNotSignedIn] only when neither held a session.
func (f *FallbackStore) Delete(issuer string) error {
	ferr := f.file.Delete(issuer)
	kerr := f.keyring.Delete(issuer)
	if errors.Is(kerr, ErrStoreUnavailable) && (ferr == nil || errors.Is(ferr, ErrNotSignedIn)) {
		return ferr
	}
	switch {
	case ferr != nil && !errors.Is(ferr, ErrNotSignedIn):
		return ferr
	case kerr != nil && !errors.Is(kerr, ErrNotSignedIn):
		return kerr
	case ferr == nil || kerr == nil:
		return nil
	}
	return ErrNotSignedIn
}
