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
// file, else the keychain, whose errors stay its own. A login (Save) goes
// to the keychain and removes the file entry; only a keychain that is not
// available ([ErrStoreUnavailable]) sends it to the file, with one warning.
// So a file entry is always the newer login. A login that goes to the file
// revokes no older keychain sign-in: a machine with no keychain has none,
// and one left by an entry too big for the keychain is not used while the
// file holds the login.
type FallbackStore struct {
	keyring Store
	file    *FileStore
	warn    io.Writer
	once    sync.Once
}

// NewFallbackStore returns the store in keyring, falling back to file; the
// warning of a login kept in the file goes to warn.
func NewFallbackStore(keyring Store, file *FileStore, warn io.Writer) *FallbackStore {
	return &FallbackStore{keyring: keyring, file: file, warn: warn}
}

// Load reads the session of issuer from the file when it holds one, else
// from the keychain.
func (f *FallbackStore) Load(issuer string) (Session, error) {
	s, err := f.file.Load(issuer)
	if !errors.Is(err, ErrNotSignedIn) {
		return s, err
	}
	return f.keyring.Load(issuer)
}

// SaveIfSession saves a refresh where its session was loaded from: the
// file when it holds an entry, else the keychain. A keychain that fails
// here is its error; the refresh never falls through to the file.
func (f *FallbackStore) SaveIfSession(issuer string, s Session) error {
	if err := f.file.SaveIfSession(issuer, s); !errors.Is(err, ErrNotSignedIn) {
		return err
	}
	return f.keyring.SaveIfSession(issuer, s)
}

// Save stores a login in the keychain and removes the older one of the
// file; with no keychain it writes the file and warns, once per store.
func (f *FallbackStore) Save(issuer string, s Session) error {
	kerr := f.keyring.Save(issuer, s)
	switch {
	case kerr == nil:
		if err := f.file.Delete(issuer); err != nil && !errors.Is(err, ErrNotSignedIn) {
			return fmt.Errorf("stored in the system keychain, but the older sign-in in %s is still used: %w", f.file.Path(issuer), err)
		}
		return nil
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
