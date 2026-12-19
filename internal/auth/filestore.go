package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FileStore is the [Store] in files, for machines with no system keychain
// (headless Linux, WSL, containers, CI), the way gh and gcloud keep theirs:
// one file per issuer in <user config dir>/emma-mcp/logins, named by the
// SHA-256 of the issuer URL, holding {v, sid, refresh_token, issuer} as
// JSON. The refresh token is not encrypted: the directory is 0700 and the
// file 0600, readable by the user only (on Windows, through the ACL of the
// user's AppData). A file is replaced by a rename, so a reader never sees
// half of one.
type FileStore struct {
	dir string
	// dirErr: there is no user config directory; no file can exist.
	dirErr error
}

// NewFileStore returns the store in the user config directory
// ([os.UserConfigDir]).
func NewFileStore() *FileStore {
	dir, err := LoginsDir()
	if err != nil {
		return &FileStore{dirErr: err}
	}
	return NewFileStoreIn(dir)
}

// LoginsDir is the directory of the sign-in files:
// <UserConfigDir>/emma-mcp/logins.
func LoginsDir() (string, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no user config directory for the sign-in file: %w", err)
	}
	return filepath.Join(cfg, "emma-mcp", "logins"), nil
}

// NewFileStoreIn returns the store in dir.
func NewFileStoreIn(dir string) *FileStore { return &FileStore{dir: dir} }

// Path is the file of the session of issuer.
func (f *FileStore) Path(issuer string) string {
	sum := sha256.Sum256([]byte(issuer))
	return filepath.Join(f.dir, hex.EncodeToString(sum[:])+".json")
}

// FileReadError is a sign-in file that is there but cannot be read (its
// mode, a directory in its place, an I/O error): not [ErrNotSignedIn] or
// [ErrUnreadable]. Its message says to remove the file by hand.
type FileReadError struct {
	Path string
	Err  error
}

func (e *FileReadError) Error() string {
	return "cannot read the stored sign-in (" + e.Path + "): " + e.Err.Error() + "; remove " + e.Path + " by hand"
}

func (e *FileReadError) Unwrap() error { return e.Err }

// fileEntry is the stored form of a [Session] in a file: the keychain
// entry and the issuer it belongs to.
type fileEntry struct {
	entry
	Issuer string `json:"issuer"`
}

// Load reads the session of issuer.
func (f *FileStore) Load(issuer string) (Session, error) {
	return f.read(issuer)
}

// Save writes s as the session of issuer. A file of a newer format is left
// as it is ([ErrNewerLogin]); an unreadable one is replaced.
func (f *FileStore) Save(issuer string, s Session) error {
	if _, err := f.read(issuer); err != nil && !errors.Is(err, ErrNotSignedIn) && !errors.Is(err, ErrUnreadable) {
		return err
	}
	return f.write(issuer, s)
}

// SaveIfSession writes s as the session of issuer when the file holds the
// same session (sid). Like the keychain it has no compare-and-set: a write
// by another process between the read and the rename here is not seen.
func (f *FileStore) SaveIfSession(issuer string, s Session) error {
	stored, err := f.read(issuer)
	if err != nil {
		return err
	}
	if stored.SID != s.SID {
		return ErrOtherLogin
	}
	return f.write(issuer, s)
}

// Sessions is the one session of issuer the file holds, if readable.
func (f *FileStore) Sessions(issuer string) []Session {
	return sessionOf(f.Load(issuer))
}

// Delete removes the session of issuer, an unreadable one included. A file
// of a newer format is left as it is ([ErrNewerLogin]).
func (f *FileStore) Delete(issuer string) error {
	if _, err := f.read(issuer); err != nil && !errors.Is(err, ErrUnreadable) {
		return err
	}
	if err := os.Remove(f.Path(issuer)); err != nil {
		return fmt.Errorf("cannot remove the sign-in file: %w", err)
	}
	return nil
}

// read reads and decodes the file of issuer: [ErrNotSignedIn] when there
// is none, [ErrNewerLogin] for a newer format whatever else it holds,
// [ErrUnreadable] when it is not one this binary wrote for issuer.
func (f *FileStore) read(issuer string) (Session, error) {
	if f.dirErr != nil {
		return Session{}, ErrNotSignedIn
	}
	raw, err := os.ReadFile(f.Path(issuer))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Session{}, ErrNotSignedIn
	case err != nil:
		return Session{}, &FileReadError{Path: f.Path(issuer), Err: err}
	}
	s, err := decodeEntry(string(raw))
	if err != nil {
		return Session{}, err
	}
	var e fileEntry
	if json.Unmarshal(raw, &e) != nil || e.Issuer != issuer {
		return Session{}, ErrUnreadable
	}
	return s, nil
}

// closeDir takes the rights of the group and others off dir: a directory
// that was there already may be open to them. The user's own are kept.
func closeDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm()&0o077 == 0 {
		return err
	}
	return os.Chmod(dir, info.Mode().Perm()&0o700)
}

// write stores s as the file of issuer, in its directory closed to others:
// a 0600 temporary file in the same directory, synced, then renamed over
// the file.
func (f *FileStore) write(issuer string, s Session) error {
	if f.dirErr != nil {
		return f.dirErr
	}
	err := os.MkdirAll(f.dir, 0o700)
	if err == nil {
		err = closeDir(f.dir)
	}
	if err != nil {
		return fmt.Errorf("cannot create the sign-in directory: %w", err)
	}
	// Strings and an int: Marshal never fails. The refresh token is what
	// the file is for; it goes to a file of the user's only.
	b, _ := json.Marshal(fileEntry{entry: entry{V: entryVersion, SID: s.SID, RefreshToken: s.RefreshToken}, Issuer: issuer}) //nolint:gosec // G117, see above
	tmp, err := os.CreateTemp(f.dir, ".login-*.tmp")
	if err != nil {
		return fmt.Errorf("cannot write the sign-in file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), f.Path(issuer))
	}
	if err != nil {
		return fmt.Errorf("cannot write the sign-in file: %w", err)
	}
	return nil
}
