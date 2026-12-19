package auth

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// memStore is a Store in memory. onLoad, when set, runs before the n-th
// Load (1-based) answers; onSave runs at the n-th SaveIfSession before it
// looks at the entry: both change the entry in the window of a refresh.
// loadErr and saveErr fail Load and the saves; saves counts the writes.
type memStore struct {
	mu      sync.Mutex
	entries map[string]Session
	loads   int
	saves   int
	updates int
	onLoad  func(m *memStore, n int)
	onSave  func(m *memStore, n int)
	loadErr func(n int) error
	saveErr error
}

func newMemStore() *memStore { return &memStore{entries: map[string]Session{}} }

func (m *memStore) Load(issuer string) (Session, error) {
	m.mu.Lock()
	m.loads++
	n := m.loads
	hook := m.onLoad
	m.mu.Unlock()
	if hook != nil {
		hook(m, n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		if err := m.loadErr(n); err != nil {
			return Session{}, err
		}
	}
	s, ok := m.entries[issuer]
	if !ok {
		return Session{}, ErrNotSignedIn
	}
	return s, nil
}

func (m *memStore) Sessions(issuer string) []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.entries[issuer]
	return sessionOf(s, map[bool]error{true: nil, false: ErrNotSignedIn}[ok])
}

func (m *memStore) Save(issuer string, s Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	m.saves++
	m.entries[issuer] = s
	return nil
}

func (m *memStore) SaveIfSession(issuer string, s Session) error {
	m.mu.Lock()
	m.updates++
	n := m.updates
	hook := m.onSave
	m.mu.Unlock()
	if hook != nil {
		hook(m, n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	stored, ok := m.entries[issuer]
	switch {
	case !ok:
		return ErrNotSignedIn
	case stored.SID != s.SID:
		return ErrOtherLogin
	}
	m.saves++
	m.entries[issuer] = s
	return nil
}

func (m *memStore) Delete(issuer string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[issuer]; !ok {
		return ErrNotSignedIn
	}
	delete(m.entries, issuer)
	return nil
}

// set stores s directly, without the hooks.
func (m *memStore) set(issuer string, s Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[issuer] = s
}

func (m *memStore) get(issuer string) (Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.entries[issuer]
	return s, ok
}

// testKey is the DPoP key of the test sessions.
var testKey = oauth.NewKey()

func testRealm(iss *testutil.Issuer) oauth.Realm {
	return oauth.Realm{Contour: oauth.Contour{Name: "test", Issuer: iss.URL()}, HTTP: iss.Client()}
}

// signedIn is a fake issuer, a store holding one of its sessions and the
// token source of that login.
func signedIn(t *testing.T) (*testutil.Issuer, *memStore, *UserTokens, *bytes.Buffer) {
	t.Helper()
	iss := testutil.NewIssuer(t)
	st := newMemStore()
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	st.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	var warn bytes.Buffer
	return iss, st, NewUserTokens(testRealm(iss), st, &syncWriter{w: &warn}), &warn
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// TestUserTokens: a call refreshes the stored session, saves the rotated
// refresh token under the same sid and keeps the access token (C2, L11).
func TestUserTokens(t *testing.T) {
	iss, st, u, warn := signedIn(t)
	before, _ := st.get(iss.URL())
	tok, err := u.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !iss.Local.Issued(tok) {
		t.Error("not an access token of the issuer")
	}
	after, _ := st.get(iss.URL())
	if after.SID != before.SID || after.RefreshToken == before.RefreshToken {
		t.Errorf("stored %v, was %v", after, before)
	}
	again, err := u.Token(context.Background())
	if err != nil || again != tok || iss.Local.Refreshes.Load() != 1 {
		t.Errorf("second Token = same %v, %v, refreshes %d", again == tok, err, iss.Local.Refreshes.Load())
	}
	if warn.Len() != 0 {
		t.Errorf("warnings: %s", warn)
	}
}

// TestUserTokens_Expiry: the access token is renewed 30 s before it
// expires, not earlier.
func TestUserTokens_Expiry(t *testing.T) {
	iss, _, u, _ := signedIn(t)
	now := time.Now()
	u.now = func() time.Time { return now }
	if _, err := u.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	exp := u.current.Expiry
	now = exp.Add(-expiryMargin - time.Second)
	if _, err := u.Token(context.Background()); err != nil || iss.Local.Refreshes.Load() != 1 {
		t.Errorf("31 s before expiry: %v, refreshes %d", err, iss.Local.Refreshes.Load())
	}
	now = exp.Add(-expiryMargin + time.Second)
	if _, err := u.Token(context.Background()); err != nil || iss.Local.Refreshes.Load() != 2 {
		t.Errorf("29 s before expiry: %v, refreshes %d", err, iss.Local.Refreshes.Load())
	}
}

// TestUserTokens_Invalidate: a refused token is renewed on the next call;
// invalidating another token changes nothing (AC9).
func TestUserTokens_Invalidate(t *testing.T) {
	iss, _, u, _ := signedIn(t)
	tok, _ := u.Token(context.Background())
	u.Invalidate("some other token")
	if again, _ := u.Token(context.Background()); again != tok {
		t.Error("invalidating another token dropped the current one")
	}
	u.Invalidate(tok)
	again, err := u.Token(context.Background())
	if err != nil || again == tok || iss.Local.Refreshes.Load() != 2 {
		t.Errorf("after Invalidate: new %v, %v, refreshes %d", again != tok, err, iss.Local.Refreshes.Load())
	}
}

// TestUserTokens_SharedRefresh is AC7: concurrent calls share one refresh.
func TestUserTokens_SharedRefresh(t *testing.T) {
	iss, _, u, _ := signedIn(t)
	toks := make([]string, 20)
	errs := make([]error, 20)
	var wg sync.WaitGroup
	for i := range toks {
		wg.Go(func() { toks[i], errs[i] = u.Token(context.Background()) })
	}
	wg.Wait()
	for i := range toks {
		if errs[i] != nil || toks[i] != toks[0] {
			t.Errorf("call %d: %v", i, errs[i])
		}
	}
	if n := iss.Local.Refreshes.Load(); n != 1 {
		t.Errorf("refreshes %d, want 1", n)
	}
}

// TestUserTokens_TwoProcesses is AC17: two token sources on one stored
// login (two emma-mcp processes) refresh at once; both work and the entry
// keeps the login's sid (no adopt).
func TestUserTokens_TwoProcesses(t *testing.T) {
	iss, st, a, warn := signedIn(t)
	b := NewUserTokens(testRealm(iss), st, &syncWriter{w: warn})
	before, _ := st.get(iss.URL())
	var wg sync.WaitGroup
	var errA, errB error
	wg.Go(func() { _, errA = a.Token(context.Background()) })
	wg.Go(func() { _, errB = b.Token(context.Background()) })
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("Token: %v, %v", errA, errB)
	}
	after, _ := st.get(iss.URL())
	if after.SID != before.SID || iss.Local.Refreshes.Load() != 2 || warn.Len() != 0 {
		t.Errorf("stored %v (was %v), refreshes %d, warnings %q", after, before, iss.Local.Refreshes.Load(), warn)
	}
}

// TestUserTokens_LaterLogin is AC6 and L7: a login or logout in another
// process takes effect on the next renewal, without a restart.
func TestUserTokens_LaterLogin(t *testing.T) {
	iss := testutil.NewIssuer(t)
	st := newMemStore()
	u := NewUserTokens(testRealm(iss), st, &bytes.Buffer{})
	if _, err := u.Token(context.Background()); errclass.Of(err) != errclass.Auth {
		t.Fatalf("before login: %v", err)
	}
	rt, sid := iss.Local.NewSession(testKey.Thumbprint())
	st.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	tok, err := u.Token(context.Background())
	if err != nil {
		t.Fatalf("after login: %v", err)
	}
	_ = st.Delete(iss.URL())
	u.Invalidate(tok)
	if _, err := u.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "not signed in to "+iss.URL()) {
		t.Errorf("after logout: %v", err)
	}
}

// TestUserTokens_Errors is AC8 and C5: why a call has no token, as the
// tool error says it.
func TestUserTokens_Errors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testutil.Issuer, *memStore)
		class int
		want  string
	}{
		{"not signed in", func(_ *testutil.Issuer, st *memStore) { st.entries = map[string]Session{} }, errclass.Auth,
			"not signed in to {issuer}: run `emma-mcp login --contour test`, or set EMMA_CLIENT_ID and EMMA_CLIENT_SECRET for service-app mode"},
		{"unreadable", func(_ *testutil.Issuer, st *memStore) { st.loadErr = always(ErrUnreadable) }, errclass.Auth,
			"stored login unreadable: run `emma-mcp login --contour test`"},
		{"newer", func(_ *testutil.Issuer, st *memStore) { st.loadErr = always(ErrNewerLogin) }, errclass.Auth,
			"stored login is from a newer emma-mcp: update emma-mcp to use the login of contour test"},
		{"keychain locked", func(_ *testutil.Issuer, st *memStore) {
			st.loadErr = always(errors.New("the keychain gave no answer in 3s (locked?)"))
		}, errclass.Auth, "the keychain gave no answer"},
		{"session expired", func(iss *testutil.Issuer, _ *memStore) { iss.Local.ExpireSessions() }, errclass.Auth,
			"session expired or revoked: run `emma-mcp login --contour test`"},
		{"client missing", func(iss *testutil.Issuer, _ *memStore) {
			iss.Local.TokenStatus.Store(401)
			iss.Local.TokenError.Store("invalid_client")
		}, errclass.Auth, "client emma-mcp-local is not available on {issuer}"},
		{"issuer 5xx", func(iss *testutil.Issuer, _ *memStore) { iss.Local.TokenStatus.Store(502) }, errclass.Unknown,
			"answered HTTP 502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			iss, st, u, _ := signedIn(t)
			tc.setup(iss, st)
			before, _ := st.get(iss.URL())
			_, err := u.Token(context.Background())
			if got := errclass.Of(err); got != tc.class {
				t.Errorf("class %d, want %d: %v", got, tc.class, err)
			}
			if want := strings.ReplaceAll(tc.want, "{issuer}", iss.URL()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want %q", err, want)
			}
			if after, _ := st.get(iss.URL()); after != before || st.saves != 0 {
				t.Errorf("the entry changed: %v", after)
			}
		})
	}
}

func always(err error) func(int) error { return func(int) error { return err } }

// TestUserTokens_ErrorNotKept: a failed renewal is not kept; the next call
// tries again.
func TestUserTokens_ErrorNotKept(t *testing.T) {
	iss, _, u, _ := signedIn(t)
	iss.Local.TokenStatus.Store(503)
	if _, err := u.Token(context.Background()); err == nil {
		t.Fatal("Token succeeded on a 503")
	}
	iss.Local.TokenStatus.Store(0)
	if _, err := u.Token(context.Background()); err != nil {
		t.Errorf("after the 503: %v", err)
	}
}

// TestUserTokens_Adopt is L11 and F1: a new login stored while a refresh
// ran (another sid) is adopted and refreshed; the entry keeps the new
// login. "before the save" changes the entry exactly between the refresh
// and its save: the rotated token of the old session is not written.
func TestUserTokens_Adopt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expired bool // the old session ended: its refresh is invalid_grant
	}{{"before the save", false}, {"old session ended", true}} {
		t.Run(tc.name, func(t *testing.T) {
			iss, st, u, _ := signedIn(t)
			old, _ := st.get(iss.URL())
			if tc.expired {
				iss.Local.ExpireSessions() // before the new login: only the old one ends
			}
			rt, sid := iss.Local.NewSession(testKey.Thumbprint())
			newLogin := func(m *memStore, n int) {
				if n == 1 {
					m.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
				}
			}
			if tc.expired {
				st.onLoad = func(m *memStore, n int) { newLogin(m, n-1) } // the re-load after the failed refresh
			} else {
				st.onSave = newLogin
			}
			if _, err := u.Token(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, _ := st.get(iss.URL())
			if got.SID != sid || got.SID == old.SID || got.RefreshToken == rt || st.saves != 1 {
				t.Errorf("stored %v (saves %d), want the new login refreshed", got, st.saves)
			}
		})
	}
}

// TestUserTokens_AdoptTwice: a login that changes again during the
// adopted refresh is an error; nothing is written.
func TestUserTokens_AdoptTwice(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	st.onSave = func(m *memStore, _ int) {
		rt, sid := iss.Local.NewSession(testKey.Thumbprint())
		m.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	}
	_, err := u.Token(context.Background())
	if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "changed twice") || st.saves != 0 {
		t.Errorf("Token: %v, saves %d", err, st.saves)
	}
}

// TestUserTokens_LogoutDuringRefresh is L11 and F1/F8: an entry deleted
// while a refresh ran (logout), exactly between the refresh and its save,
// is "not signed in" and is not written again.
func TestUserTokens_LogoutDuringRefresh(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	st.onSave = func(m *memStore, n int) {
		if n == 1 {
			_ = m.Delete(iss.URL())
		}
	}
	_, err := u.Token(context.Background())
	if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "not signed in to "+iss.URL()) {
		t.Errorf("Token: %v", err)
	}
	if _, ok := st.get(iss.URL()); ok || st.saves != 0 {
		t.Error("the logout was undone")
	}
}

// TestUserTokens_ChangedUnreadable: the save finds another login and the
// entry cannot be read again: an error, nothing written.
func TestUserTokens_ChangedUnreadable(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	st.onSave = func(m *memStore, _ int) {
		rt, sid := iss.Local.NewSession(testKey.Thumbprint())
		m.set(iss.URL(), Session{RefreshToken: rt, SID: sid, Key: testKey})
	}
	st.loadErr = func(n int) error {
		if n == 2 {
			return errors.New("the keychain refused: busy")
		}
		return nil
	}
	_, err := u.Token(context.Background())
	if errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "the stored login changed while refreshing: call again") || st.saves != 0 {
		t.Errorf("Token: %v, saves %d", err, st.saves)
	}
}

// TestUserTokens_NotSaved: a renewal whose save fails for another reason
// than a changed entry still serves its token and warns once, without the
// token.
func TestUserTokens_NotSaved(t *testing.T) {
	iss, st, u, warn := signedIn(t)
	before, _ := st.get(iss.URL())
	st.saveErr = errors.New("the keychain refused: read-only")
	tok, err := u.Token(context.Background())
	if err != nil || warn.String() != "emma-mcp: refreshed the login but could not save it: the keychain refused: read-only\n" {
		t.Errorf("save error: %v, warnings %q", err, warn)
	}
	if after, _ := st.get(iss.URL()); after != before {
		t.Error("written despite the error")
	}
	if strings.Contains(warn.String(), tok) || strings.Contains(warn.String(), before.RefreshToken) {
		t.Error("a warning shows a token")
	}
}

// TestUserTokens_CallerGivesUp: a caller that stops waiting gets its
// context's error; the renewal runs to its end and its token is kept.
func TestUserTokens_CallerGivesUp(t *testing.T) {
	iss, st, u, _ := signedIn(t)
	release := make(chan struct{})
	st.onLoad = func(_ *memStore, n int) {
		if n == 1 {
			<-release
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := u.Token(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Token: %v", err)
	}
	close(release)
	if _, err := u.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := iss.Local.Refreshes.Load(); n != 1 {
		t.Errorf("refreshes %d, want 1 (the detached renewal)", n)
	}
}
