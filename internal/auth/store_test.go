package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// The keyring tests use go-keyring's in-memory mock, never the system
// keychain; the mock is global, so they do not run in parallel.

const testIssuer = "https://auth.example.test/auth/realms/emma"

func mockKeyring(t *testing.T) {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
}

// offlineToken is a refresh token the size Keycloak 26 issues for an
// offline session.
func offlineToken() string {
	return testutil.Unsigned(map[string]any{
		"exp": 0, "iat": 1765000000, "jti": "onrtrt:2a3b4c5d-6e7f-4a8b-9c0d-1e2f3a4b5c6d",
		"iss": "https://auth.staging.emma.ms/auth/realms/emma", "aud": "https://auth.staging.emma.ms/auth/realms/emma",
		"sub": "0b9f8e7d-6c5b-4a39-8271-605f4e3d2c1b", "typ": "Offline", "azp": "emma-mcp-local",
		"sid": "4f3e2d1c-0b9a-4876-9543-210fedcba987", "scope": "openid offline_access email profile web-origins acr roles basic",
	}) + strings.Repeat("s", 342) // an RS256 signature
}

// TestKeyringStore is AC2: the entry under service emma-mcp, account the
// issuer, holds only {v, sid, refresh_token} and is at most 2 KB.
func TestKeyringStore(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	s := Session{RefreshToken: offlineToken(), SID: "sid-1"}
	if err := k.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	got, err := k.Load(testIssuer)
	if err != nil || got != s {
		t.Fatalf("Load = %v, %v", got, err)
	}
	raw, err := keyring.Get("emma-mcp", testIssuer)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 3 || fields["v"] != 2.0 || fields["sid"] != "sid-1" || fields["refresh_token"] != s.RefreshToken {
		t.Errorf("entry fields %v", keys(fields))
	}
	if len(raw) > 2048 {
		t.Errorf("entry is %d bytes, over 2 KB", len(raw))
	}
	if _, err := k.Load("https://other.example.test/auth/realms/emma"); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("another issuer: %v", err)
	}
	if err := k.Delete(testIssuer); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Load(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("after Delete: %v", err)
	}
	if err := k.Delete(testIssuer); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Delete again: %v", err)
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestKeyringStore_Entries: what Load makes of a stored entry (AC8, AC12).
func TestKeyringStore_Entries(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	for _, tc := range []struct {
		raw  string
		want error
	}{
		{`not json`, ErrUnreadable},
		{`{"sid":"s","refresh_token":"r"}`, ErrUnreadable},
		{`{"v":2,"refresh_token":"r"}`, ErrUnreadable},
		{`{"v":2,"sid":"s"}`, ErrUnreadable},
		{`{"v":3,"sid":"s","refresh_token":"r"}`, ErrNewerLogin},
		{`{"v":2,"sid":"s","refresh_token":"r","extra":true}`, nil},
		{`{"v":0,"sid":"s","refresh_token":"r"}`, ErrUnreadable},
		{`{"v":1,"sid":"s","refresh_token":"r"}`, ErrUnreadable},
		{`{"v":1,"sid":"s","refresh_token":"r","dpop_key":"AAAA"}`, ErrUnreadable},
	} {
		if err := keyring.Set("emma-mcp", testIssuer, tc.raw); err != nil {
			t.Fatal(err)
		}
		if _, err := k.Load(testIssuer); !errors.Is(err, tc.want) {
			t.Errorf("Load(%s) = %v, want %v", tc.raw, err, tc.want)
		}
	}
	if ErrUnreadable.Error() != "stored login unreadable" ||
		ErrNewerLogin.Error() != "stored login is from a newer emma-mcp" {
		t.Error("AC8 texts changed")
	}
}

// TestKeyringStore_Version1 is R7: an entry of an earlier build, which also
// held a DPoP key, is unreadable with the hint to sign in again; that login
// writes over it.
func TestKeyringStore_Version1(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	_ = keyring.Set("emma-mcp", testIssuer, `{"v":1,"sid":"s1","refresh_token":"r1","dpop_key":"AAAA"}`)
	_, err := k.Load(testIssuer)
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("Load = %v, want %v", err, ErrUnreadable)
	}
	if hint := StoreHint(err, "test").Error(); hint != "stored login unreadable: run `emma-mcp login --contour test`" {
		t.Errorf("hint %q", hint)
	}
	s := Session{RefreshToken: "r2", SID: "s2"}
	if err := k.Save(testIssuer, s); err != nil {
		t.Fatalf("Save over version 1: %v", err)
	}
	if got, err := k.Load(testIssuer); err != nil || got != s {
		t.Errorf("Load = %v, %v", got, err)
	}
}

// TestStoreHint is F7: the hint of an unusable entry names the contour of
// the login, as "not signed in" does.
func TestStoreHint(t *testing.T) {
	other := errors.New("the keychain refused: busy")
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrUnreadable, "stored login unreadable: run `emma-mcp login --contour dev`"},
		{ErrNewerLogin, "stored login is from a newer emma-mcp: update emma-mcp to use the login of contour dev"},
		{other, "the keychain refused: busy"},
	} {
		got := StoreHint(tc.err, "dev")
		if got.Error() != tc.want || !errors.Is(got, tc.err) {
			t.Errorf("StoreHint(%v) = %v, want %q", tc.err, got, tc.want)
		}
	}
}

// TestKeyringStore_SaveIfSession is F1/F8: a refresh writes only over the
// entry of its own session; no entry (a logout), another sid (a new login),
// an unreadable or newer entry is refused and left as it is.
func TestKeyringStore_SaveIfSession(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	s := Session{RefreshToken: "r2", SID: "s1"}
	if err := k.SaveIfSession(testIssuer, s); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("no entry: %v", err)
	}
	if _, err := keyring.Get("emma-mcp", testIssuer); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("a logged-out entry was written again: %v", err)
	}
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"other sid", `{"v":2,"sid":"s2","refresh_token":"r"}`, ErrOtherLogin},
		{"newer", `{"v":3,"sid":"s1","refresh_token":"r"}`, ErrNewerLogin},
		{"version 1", `{"v":1,"sid":"s1","refresh_token":"r1","dpop_key":"AAAA"}`, ErrUnreadable},
		{"unreadable", "garbage", ErrUnreadable},
	} {
		_ = keyring.Set("emma-mcp", testIssuer, tc.raw)
		if err := k.SaveIfSession(testIssuer, s); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if raw, _ := keyring.Get("emma-mcp", testIssuer); raw != tc.raw {
			t.Errorf("%s: the entry changed", tc.name)
		}
	}
	_ = keyring.Set("emma-mcp", testIssuer, `{"v":2,"sid":"s1","refresh_token":"r1"}`)
	if err := k.SaveIfSession(testIssuer, s); err != nil {
		t.Fatalf("same sid: %v", err)
	}
	if got, err := k.Load(testIssuer); err != nil || got != s {
		t.Errorf("Load = %v, %v", got, err)
	}
}

// entryKeyring is a keychain backend holding at most one entry, raw (when
// held), that it reads with getErr, writes with setErr and deletes with
// deleteErr.
type entryKeyring struct {
	raw                       string
	held                      bool
	getErr, setErr, deleteErr error
}

func (e *entryKeyring) Get(string, string) (string, error) {
	switch {
	case e.getErr != nil:
		return "", e.getErr
	case !e.held:
		return "", keyring.ErrNotFound
	}
	return e.raw, nil
}

func (e *entryKeyring) Set(_, _, raw string) error {
	if e.setErr != nil {
		return e.setErr
	}
	e.raw, e.held = raw, true
	return nil
}

func (e *entryKeyring) Delete(string, string) error {
	if e.deleteErr != nil {
		return e.deleteErr
	}
	e.held = false
	return nil
}

// TestKeyringStore_TakeBack: DeleteIfSession and ReplaceIfSession act only
// when the entry holds the session itself (its sid and refresh token):
// the one deletes it, the other writes the sign-in it replaced. Another
// sid, another refresh token of the same sid (a login inside the same SSO
// session), no entry, an entry that cannot be read or a keychain that does
// not answer change nothing, and a delete or write the keychain refuses
// after the read is that refusal.
func TestKeyringStore_TakeBack(t *testing.T) {
	const ours = `{"v":2,"sid":"sid-a","refresh_token":"ra"}`
	s, prev := Session{RefreshToken: "ra", SID: "sid-a"}, Session{RefreshToken: "rp", SID: "sid-p"}
	refused := errors.New("access denied")
	for _, op := range []struct {
		name     string
		call     func(k *KeyringStore) error
		wantHeld bool   // the entry is there after a take-back
		wantRaw  string // and holds this
	}{
		{name: "DeleteIfSession", call: func(k *KeyringStore) error { return k.DeleteIfSession(testIssuer, s) }},
		{
			name: "ReplaceIfSession", call: func(k *KeyringStore) error { return k.ReplaceIfSession(testIssuer, s, prev) },
			wantHeld: true, wantRaw: `{"v":2,"sid":"sid-p","refresh_token":"rp"}`,
		},
	} {
		for _, tc := range []struct {
			name     string
			backend  *entryKeyring
			wantErr  error
			wantMsg  string // the error, when it is not a sentinel
			wantHeld bool   // the entry is still there, unchanged
		}{
			{name: "same session", backend: &entryKeyring{raw: ours, held: true}},
			{
				name: "other sid, same refresh token", backend: &entryKeyring{raw: `{"v":2,"sid":"sid-b","refresh_token":"ra"}`, held: true},
				wantErr: ErrOtherLogin, wantHeld: true,
			},
			{
				name: "same sid, other refresh token", backend: &entryKeyring{raw: `{"v":2,"sid":"sid-a","refresh_token":"rb"}`, held: true},
				wantErr: ErrOtherLogin, wantHeld: true,
			},
			{name: "other sid", backend: &entryKeyring{raw: `{"v":2,"sid":"sid-b","refresh_token":"rb"}`, held: true}, wantErr: ErrOtherLogin, wantHeld: true},
			{name: "no entry", backend: &entryKeyring{}, wantErr: ErrNotSignedIn},
			{name: "unreadable entry", backend: &entryKeyring{raw: "{not json", held: true}, wantErr: ErrUnreadable, wantHeld: true},
			{name: "newer entry", backend: &entryKeyring{raw: `{"v":3,"sid":"sid-a"}`, held: true}, wantErr: ErrNewerLogin, wantHeld: true},
			{
				name: "no keychain", backend: &entryKeyring{raw: ours, held: true, getErr: keyring.ErrUnsupportedPlatform},
				wantErr: ErrStoreUnavailable, wantHeld: true,
			},
			{
				name: "refused after the read", backend: &entryKeyring{raw: ours, held: true, setErr: refused, deleteErr: refused},
				wantErr: refused, wantMsg: "the keychain refused: access denied", wantHeld: true,
			},
		} {
			t.Run(op.name+"/"+tc.name, func(t *testing.T) {
				raw := tc.backend.raw
				err := op.call(&KeyringStore{backend: tc.backend, timeout: time.Second})
				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) || (tc.wantMsg != "" && err.Error() != tc.wantMsg) {
					t.Errorf("%s = %v, want %v %q", op.name, err, tc.wantErr, tc.wantMsg)
				}
				wantHeld, wantRaw := tc.wantHeld, raw
				if tc.wantErr == nil {
					wantHeld, wantRaw = op.wantHeld, op.wantRaw
				}
				if tc.backend.held != wantHeld || (wantHeld && tc.backend.raw != wantRaw) {
					t.Errorf("entry held %v, %q; want held %v, %q", tc.backend.held, tc.backend.raw, wantHeld, wantRaw)
				}
			})
		}
	}
}

// TestKeyringStore_NewerEntryKept: an entry of a newer format is neither
// overwritten nor deleted; an unreadable one is replaced or deleted.
func TestKeyringStore_NewerEntryKept(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	const newer = `{"v":3,"sid":"s","refresh_token":"r"}`
	_ = keyring.Set("emma-mcp", testIssuer, newer)
	if err := k.Save(testIssuer, Session{RefreshToken: "r2", SID: "s2"}); !errors.Is(err, ErrNewerLogin) {
		t.Errorf("Save over newer: %v", err)
	}
	if err := k.Delete(testIssuer); !errors.Is(err, ErrNewerLogin) {
		t.Errorf("Delete newer: %v", err)
	}
	if raw, _ := keyring.Get("emma-mcp", testIssuer); raw != newer {
		t.Errorf("the newer entry changed: %s", raw)
	}

	_ = keyring.Set("emma-mcp", testIssuer, "garbage")
	if err := k.Save(testIssuer, Session{RefreshToken: "r2", SID: "s2"}); err != nil {
		t.Errorf("Save over unreadable: %v", err)
	}
	if s, err := k.Load(testIssuer); err != nil || s.SID != "s2" {
		t.Errorf("Load = %v, %v", s, err)
	}
	_ = keyring.Set("emma-mcp", testIssuer, "garbage")
	if err := k.Delete(testIssuer); err != nil {
		t.Errorf("Delete unreadable: %v", err)
	}
	if _, err := keyring.Get("emma-mcp", testIssuer); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("the unreadable entry is still there: %v", err)
	}
}

// TestKeyringStore_Refused: a keychain that refuses is an error of its
// own, not "not signed in" (AC12).
func TestKeyringStore_Refused(t *testing.T) {
	keyring.MockInitWithError(errors.New("org.freedesktop.DBus.Error.ServiceUnknown"))
	t.Cleanup(keyring.MockInit)
	k := NewKeyringStore()
	for name, err := range map[string]error{
		"Load":   second(k.Load(testIssuer)),
		"Save":   k.Save(testIssuer, Session{RefreshToken: "r", SID: "s"}),
		"Delete": k.Delete(testIssuer),
	} {
		if err == nil || errors.Is(err, ErrNotSignedIn) || !strings.HasPrefix(err.Error(), "the keychain refused: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// TestKeyringStore_Sessions: the one session the keychain holds, none when
// there is no entry, an unreadable one (version 1) or a keychain that
// refuses.
func TestKeyringStore_Sessions(t *testing.T) {
	mockKeyring(t)
	k := NewKeyringStore()
	if got := k.Sessions(testIssuer); len(got) != 0 {
		t.Errorf("no entry: %v", got)
	}
	s := Session{RefreshToken: "r", SID: "sid-1"}
	if err := k.Save(testIssuer, s); err != nil {
		t.Fatal(err)
	}
	if got := k.Sessions(testIssuer); len(got) != 1 || got[0] != s {
		t.Errorf("Sessions = %v, want %v", got, s)
	}
	if err := keyring.Set("emma-mcp", testIssuer, `{"v":1,"sid":"x","refresh_token":"y"}`); err != nil {
		t.Fatal(err)
	}
	if got := k.Sessions(testIssuer); len(got) != 0 {
		t.Errorf("version 1 entry: %v", got)
	}
	keyring.MockInitWithError(errors.New("org.freedesktop.DBus.Error.ServiceUnknown"))
	if got := k.Sessions(testIssuer); len(got) != 0 {
		t.Errorf("refusing keychain: %v", got)
	}
}

// slowKeyring answers after delay; setErr fails every Set.
type slowKeyring struct {
	delay  time.Duration
	stored string
	setErr error
}

func (s *slowKeyring) Get(string, string) (string, error) {
	time.Sleep(s.delay)
	if s.stored == "" {
		return "", keyring.ErrNotFound
	}
	return s.stored, nil
}
func (s *slowKeyring) Set(_, _, p string) error    { s.stored = p; return s.setErr }
func (s *slowKeyring) Delete(string, string) error { return nil }

// TestKeyringStore_Locked: a keychain that does not answer in time (a
// locked keychain waiting for a password) is an error after the timeout,
// not a hang (AC12, L4 read > 3 s).
func TestKeyringStore_Locked(t *testing.T) {
	k := &KeyringStore{backend: &slowKeyring{delay: time.Second}, timeout: 20 * time.Millisecond}
	start := time.Now()
	_, err := k.Load(testIssuer)
	if err == nil || err.Error() != "the keychain gave no answer in 20ms (locked?)" {
		t.Errorf("Load: %v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Errorf("Load waited %s", time.Since(start))
	}
	if NewKeyringStore().timeout != 3*time.Second {
		t.Error("the keychain timeout is not 3 s")
	}
}

// TestSession_Redacted is AC11: printing a session shows no token.
func TestSession_Redacted(t *testing.T) {
	s := Session{RefreshToken: "refresh-secret", SID: "sid-1"}
	out := fmt.Sprintf("%v %+v %#v %s", s, s, s, s)
	if strings.Contains(out, "refresh-secret") || !strings.Contains(out, "session sid-1") {
		t.Errorf("printed %q", out)
	}
}
