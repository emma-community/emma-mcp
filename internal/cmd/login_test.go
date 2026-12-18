package cmd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// browser plays the user's browser: it loads the loopback sign-in page,
// clicks the link of the identity provider pick ("" is email and password),
// follows the issuer's redirect to the callback and keeps every URL it saw.
type browser struct {
	pick string
	mu   sync.Mutex
	urls []string
	wg   sync.WaitGroup
}

// linkFor loads the sign-in page at pageURL and returns the link whose
// kc_idp_hint is pick.
func linkFor(pageURL, pick string) (string, error) {
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, pageURL, http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	for _, l := range testutil.PageLinks(string(body)) {
		if u, err := url.Parse(l.URL); err == nil && u.Query().Get("kc_idp_hint") == pick {
			return l.URL, nil
		}
	}
	return "", errors.New("no link for " + pick + " on the page " + string(body))
}

// open is App.Open.
func (b *browser) open(u string) error {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		hc := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			b.mu.Lock()
			b.urls = append(b.urls, req.URL.String())
			b.mu.Unlock()
			return nil
		}}
		link, err := linkFor(u, b.pick)
		if err != nil {
			return
		}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, link, http.NoBody)
		if resp, err := hc.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	return nil
}

// codes are the authorization codes the issuer sent to the callback.
func (b *browser) codes() []string {
	b.wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, s := range b.urls {
		if u, err := url.Parse(s); err == nil && u.Query().Get("code") != "" {
			out = append(out, u.Query().Get("code"))
		}
	}
	return out
}

// login runs emma-mcp login with the browser and returns the exit code.
func (s *stand) login(b *browser, args ...string) int {
	a := s.app()
	a.Open = b.open
	a.LoginTimeout = 10 * time.Second
	return a.Run(s.t.Context(), append([]string{"login"}, args...))
}

// noSecrets fails when stdout or stderr shows a token or a code (AC11).
func (s *stand) noSecrets(b *browser, secrets ...string) {
	s.t.Helper()
	out := s.stdout.String() + s.stderr.String()
	if strings.Contains(out, "eyJ") {
		s.t.Error("the output shows a JWT")
	}
	for _, v := range append(secrets, b.codes()...) {
		if v != "" && strings.Contains(out, v) {
			s.t.Errorf("the output shows a secret (%d chars)", len(v))
		}
	}
}

// TestLogin: login stores the sign-in of the contour and names the user;
// only the refresh token and the sid are kept (AC2, AC11).
func TestLogin(t *testing.T) {
	s := newStand(t)
	b := &browser{}
	if code := s.login(b, "--contour", "test"); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	got, ok := s.store.get(s.test.Issuer)
	if !ok || got.RefreshToken == "" || got.SID == "" || !s.iss.Local.Alive(got.SID) {
		t.Fatalf("stored %v %v", got, ok)
	}
	if want := "Signed in as " + testutil.UserEmail + " (" + s.test.Issuer + ")\n"; s.stdout.String() != want {
		t.Errorf("stdout %q, want %q", s.stdout.String(), want)
	}
	if strings.Contains(s.stderr.String(), "service-app credentials") {
		t.Errorf("stderr warns of credentials that are not set: %s", s.stderr.String())
	}
	if s.iss.Local.CodeGrants.Load() != 1 || s.iss.Local.Revokes.Load() != 0 {
		t.Errorf("code grants %d, revokes %d", s.iss.Local.CodeGrants.Load(), s.iss.Local.Revokes.Load())
	}
	s.noSecrets(b, got.RefreshToken)
}

// TestLogin_DefaultContour: without --contour, login and logout take the
// current context's contour (L6): its API URL (a file's or EMMA_API_URL)
// decides first, then its contour field. A custom API URL has no contour,
// so the user is told to name one.
func TestLogin_DefaultContour(t *testing.T) {
	const devURL = "https://api.dev.emma.ms/external"
	for _, tt := range []struct {
		name, config string
		env          map[string]string
		// want is the contour looked up, or a part of the USAGE error.
		want  string
		fails bool
	}{
		{name: "contour field", config: "current-context: c\ncontexts:\n  - name: c\n    contour: staging\n", want: "staging"},
		{name: "api-url of dev", config: "current-context: c\ncontexts:\n  - name: c\n    api-url: " + devURL + "\n", want: "dev"},
		{name: "api-url wins over the contour field",
			config: "current-context: c\ncontexts:\n  - name: c\n    contour: prod\n    api-url: " + devURL + "\n", want: "dev"},
		{name: "EMMA_API_URL wins over the contour field", config: "current-context: c\ncontexts:\n  - name: c\n    contour: prod\n",
			env: map[string]string{"EMMA_API_URL": devURL}, want: "dev"},
		{name: "custom api-url", config: "current-context: c\ncontexts:\n  - name: c\n    api-url: https://example.test/api\n",
			fails: true, want: "the current context c uses the custom API URL https://example.test/api: pass --contour"},
		{name: "custom EMMA_API_URL", config: "current-context: c\ncontexts:\n  - name: c\n    contour: staging\n",
			env: map[string]string{"EMMA_API_URL": "https://example.test/api"}, fails: true,
			want: "the current context c uses the custom API URL https://example.test/api: pass --contour"},
		{name: "custom EMMA_API_URL, no context", config: "contexts: []\n",
			env: map[string]string{"EMMA_API_URL": "https://example.test/api"}, fails: true,
			want: "the API URL https://example.test/api (no current context) is not a standard contour's: pass --contour"},
	} {
		for _, cmd := range []string{"login", "logout"} {
			t.Run(tt.name+"/"+cmd, func(t *testing.T) {
				s := newStand(t)
				s.config(tt.config)
				for k, v := range tt.env {
					s.env[k] = v
				}
				var asked []string
				a := s.app()
				a.Contour = func(name string) (oauth.Contour, error) {
					asked = append(asked, name)
					return s.test, nil
				}
				a.Open = (&browser{}).open
				code := a.Run(t.Context(), []string{cmd})
				if tt.fails {
					if code != 1 || !strings.Contains(s.stderr.String(), tt.want) || len(asked) != 0 {
						t.Errorf("exit %d, stderr %q, looked up %q; want exit 1 with %q", code, s.stderr.String(), asked, tt.want)
					}
					return
				}
				if code != 0 {
					t.Fatalf("exit %d: %s", code, s.stderr.String())
				}
				if len(asked) != 1 || asked[0] != tt.want {
					t.Errorf("contours looked up %q, want [%s]", asked, tt.want)
				}
			})
		}
	}
}

// TestLogin_ConfigFlag: --config names the file whose current context
// gives the default contour, for login and logout alike (L6).
func TestLogin_ConfigFlag(t *testing.T) {
	for _, cmd := range []string{"login", "logout"} {
		t.Run(cmd, func(t *testing.T) {
			s := newStand(t)
			s.config("current-context: c\ncontexts:\n  - name: c\n    contour: env-default\n")
			p := filepath.Join(t.TempDir(), "flag.yaml")
			if err := os.WriteFile(p, []byte("current-context: f\ncontexts:\n  - name: f\n    contour: staging\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var asked []string
			a := s.app()
			a.Contour = func(name string) (oauth.Contour, error) {
				asked = append(asked, name)
				return s.test, nil
			}
			a.Open = (&browser{}).open
			if code := a.Run(t.Context(), []string{cmd, "--config", p}); code != 0 {
				t.Fatalf("exit %d: %s", code, s.stderr.String())
			}
			if len(asked) != 1 || asked[0] != "staging" {
				t.Errorf("contours looked up %q, want the --config file's", asked)
			}
		})
	}
}

// TestLogin_ContourIgnoresConfig: with --contour the config file is not
// needed, so a broken one fails neither login nor logout (L6).
func TestLogin_ContourIgnoresConfig(t *testing.T) {
	for _, cfg := range []string{"contexts: [:", "current-context: gone\ncontexts: []\n"} {
		s := newStand(t)
		s.config(cfg)
		if code := s.login(&browser{}, "--contour", "test"); code != 0 {
			t.Fatalf("login with config %q: exit %d: %s", cfg, code, s.stderr.String())
		}
		if _, ok := s.store.get(s.test.Issuer); !ok {
			t.Fatalf("login with config %q stored nothing", cfg)
		}
		if code := s.app().Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
			t.Fatalf("logout with config %q: exit %d: %s", cfg, code, s.stderr.String())
		}
		if _, ok := s.store.get(s.test.Issuer); ok {
			t.Errorf("logout with config %q kept the entry", cfg)
		}
	}
}

// TestLogin_Again: a second login replaces the first and revokes it (L7);
// a failed revoke is one line on stderr and no failure.
func TestLogin_Again(t *testing.T) {
	for _, revokeStatus := range []int32{0, http.StatusServiceUnavailable} {
		s := newStand(t)
		old := s.signIn()
		s.iss.Local.RevokeStatus.Store(revokeStatus)
		b := &browser{}
		if code := s.login(b); code != 0 {
			t.Fatalf("exit %d: %s", code, s.stderr.String())
		}
		got, _ := s.store.get(s.test.Issuer)
		if got.SID == old || !s.iss.Local.Alive(got.SID) {
			t.Errorf("stored sid %q, old %q", got.SID, old)
		}
		warned := strings.Contains(s.stderr.String(), "could not revoke the previous sign-in")
		if revokeStatus == 0 && (s.iss.Local.Alive(old) || warned) {
			t.Errorf("old session alive %v, warned %v", s.iss.Local.Alive(old), warned)
		}
		if revokeStatus != 0 && !warned {
			t.Errorf("no warning of the failed revoke: %s", s.stderr.String())
		}
		s.noSecrets(b, got.RefreshToken)
	}
}

// TestLogin_ServiceCredentials: login warns when stdio would still act as a
// service app, but signs in.
func TestLogin_ServiceCredentials(t *testing.T) {
	for _, tt := range []struct {
		name   string
		config string
		env    map[string]string
	}{
		{name: "env id", env: map[string]string{"EMMA_CLIENT_ID": "x"}},
		{name: "env secret", env: map[string]string{"EMMA_CLIENT_SECRET": "x"}},
		{name: "context id", config: credsContext},
		{name: "context secret", config: "current-context: c\ncontexts:\n  - name: c\n    client-secret: x\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			if tt.config != "" {
				s.config(tt.config)
			}
			for k, v := range tt.env {
				s.env[k] = v
			}
			if code := s.login(&browser{}); code != 0 {
				t.Fatalf("exit %d: %s", code, s.stderr.String())
			}
			if !strings.Contains(s.stderr.String(), "service-app credentials are set too: stdio will act as you unless you pass --context") {
				t.Errorf("stderr %q lacks the warning", s.stderr.String())
			}
		})
	}
}

// TestLogin_Fails: a failed login exits 1 and stores nothing; tokens it got
// are revoked (AC3, C2, C3).
func TestLogin_Fails(t *testing.T) {
	keychainDown := errors.New("keychain locked")
	for _, tt := range []struct {
		name    string
		setup   func(*stand)
		want    string
		revokes int32
		grants  int32
	}{
		{name: "the user says no", setup: func(s *stand) { s.iss.Local.Deny.Store("access_denied") },
			want: "the user said no"},
		{name: "not an offline token", setup: func(s *stand) { s.iss.Local.Shape(testutil.TokenShape{RefreshTyp: "Refresh"}) },
			want: "offline", revokes: 1, grants: 1},
		{name: "no refresh token", setup: func(s *stand) { s.iss.Local.Shape(testutil.TokenShape{NoRefresh: true}) },
			want: "refresh token", grants: 1},
		{name: "store refuses", setup: func(s *stand) { s.store.saveErr = keychainDown },
			want: "could not store the sign-in: keychain locked", revokes: 1, grants: 1},
		{name: "newer entry kept", setup: func(s *stand) { s.store.loadErr = auth.ErrNewerLogin },
			want: auth.ErrNewerLogin.Error()},
		{name: "keychain down", setup: func(s *stand) { s.store.loadErr = keychainDown },
			want: "cannot use the system keychain (keychain locked): use a service app instead, set EMMA_CLIENT_ID and EMMA_CLIENT_SECRET"},
		{name: "unknown contour", setup: func(s *stand) { s.config("current-context: c\ncontexts:\n  - name: c\n    contour: moon\n") },
			want: `unknown contour "moon"`},
		{name: "unreadable config", setup: func(s *stand) { s.config("contexts: [:") },
			want: "parsing config"},
		{name: "missing current context", setup: func(s *stand) { s.config("current-context: gone\ncontexts: []\n") },
			want: "gone"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			tt.setup(s)
			b := &browser{}
			if code := s.login(b); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			if !strings.Contains(s.stderr.String(), tt.want) {
				t.Errorf("stderr %q lacks %q", s.stderr.String(), tt.want)
			}
			if _, ok := s.store.get(s.test.Issuer); ok || s.stdout.String() != "" {
				t.Errorf("stored %v, stdout %q", ok, s.stdout.String())
			}
			if g, r := s.iss.Local.CodeGrants.Load(), s.iss.Local.Revokes.Load(); g != tt.grants || r != tt.revokes {
				t.Errorf("code grants %d, revokes %d; want %d, %d", g, r, tt.grants, tt.revokes)
			}
			s.noSecrets(b)
		})
	}
}

// TestLogin_UnreadableReplaced: an entry this binary cannot read is
// replaced, and not revoked (C9).
func TestLogin_UnreadableReplaced(t *testing.T) {
	s := newStand(t)
	s.store.loadErr = auth.ErrUnreadable
	if code := s.login(&browser{}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if _, ok := s.store.get(s.test.Issuer); !ok || s.iss.Local.Revokes.Load() != 0 {
		t.Errorf("stored %v, revokes %d", ok, s.iss.Local.Revokes.Load())
	}
}

// TestLogin_NoBrowser: --no-browser prints the loopback page URL, not the
// issuer's, and opens nothing; with no callback the wait ends at the timeout,
// nothing stored.
func TestLogin_NoBrowser(t *testing.T) {
	s := newStand(t)
	a := s.app()
	a.Open = func(string) error { t.Error("opened a browser"); return nil }
	a.LoginTimeout = 50 * time.Millisecond
	if code := a.Run(t.Context(), []string{"login", "--no-browser"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	errOut := s.stderr.String()
	if !loopbackLine.MatchString(errOut) || strings.Contains(errOut, "/protocol/openid-connect/auth") || !strings.Contains(errOut, "50ms") {
		t.Errorf("stderr %q", errOut)
	}
	if _, ok := s.store.get(s.test.Issuer); ok {
		t.Error("stored a sign-in")
	}
}

// TestLogin_NoBrowserPage: the URL --no-browser prints is the sign-in page of
// the running login: its link for an identity provider leads through the
// issuer to the callback, and the login ends signed in.
func TestLogin_NoBrowserPage(t *testing.T) {
	s := newStand(t)
	a := s.app()
	a.LoginTimeout = 10 * time.Second
	done := make(chan int, 1)
	go func() { done <- a.Run(t.Context(), []string{"login", "--no-browser"}) }()
	var page string
	for deadline := time.Now().Add(10 * time.Second); page == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if m := loopbackLine.FindStringSubmatch(s.stderr.String()); m != nil {
			page = m[2]
		}
	}
	if page == "" {
		t.Fatalf("no page URL on stderr: %s", s.stderr.String())
	}
	b := &browser{pick: "github"}
	_ = b.open(page)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if _, ok := s.store.get(s.test.Issuer); !ok || s.iss.Local.LastAuthorize().Get("kc_idp_hint") != "github" || len(b.codes()) != 1 {
		t.Errorf("stored %v, authorization request %v", ok, s.iss.Local.LastAuthorize())
	}
}

// loopbackLine matches the loopback sign-in page URL alone on a line.
var loopbackLine = regexp.MustCompile(`(?m)(^|\s)(http://127\.0\.0\.1:\d+/)$`)

// TestLogin_SystemBrowser: without App.Open, login opens the URL with the
// system opener (a fake on PATH here).
func TestLogin_SystemBrowser(t *testing.T) {
	opened := fakeOpener(t)
	s := newStand(t)
	a := s.app()
	a.LoginTimeout = 10 * time.Second
	done := make(chan int, 1)
	go func() { done <- a.Run(t.Context(), []string{"login"}) }()
	b := &browser{}
	_ = b.open(waitFile(t, opened))
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if _, ok := s.store.get(s.test.Issuer); !ok {
		t.Error("nothing stored")
	}
	if !loopbackLine.MatchString(s.stderr.String()) || strings.Contains(s.stderr.String(), "/protocol/openid-connect/auth") {
		t.Errorf("stderr %q", s.stderr.String())
	}
}

// TestOpenBrowser: the opener starts the system command with the URL, and
// says so when there is none.
func TestOpenBrowser(t *testing.T) {
	opened := fakeOpener(t)
	if err := openBrowser(t.Context())("http://127.0.0.1:1/x?a=b"); err != nil {
		t.Fatal(err)
	}
	if got := waitFile(t, opened); got != "http://127.0.0.1:1/x?a=b" {
		t.Errorf("opened %q", got)
	}
	t.Setenv("PATH", t.TempDir())
	if err := openBrowser(t.Context())("http://127.0.0.1:1/x"); err == nil {
		t.Error("no error without an opener")
	}
}

// fakeOpener puts a fake system opener first on PATH; it writes the URL it
// is given to the returned file.
func fakeOpener(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the opener is rundll32")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "opened")
	script := "#!/bin/sh\nprintf '%s' \"$1\" > " + out + ".tmp && mv " + out + ".tmp " + out + "\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

// waitFile returns the content of path once it exists.
func waitFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil { //nolint:gosec // a test file
			return string(b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never written", path)
	return ""
}

// TestLogout: logout revokes the stored sign-in and removes it (L7, AC10).
func TestLogout(t *testing.T) {
	s := newStand(t)
	sid := s.signIn()
	if code := s.app().Run(t.Context(), []string{"logout", "--contour", "test"}); code != 0 {
		t.Fatalf("exit %d: %s", code, s.stderr.String())
	}
	if _, ok := s.store.get(s.test.Issuer); ok || s.iss.Local.Alive(sid) || s.iss.Local.Revokes.Load() != 1 {
		t.Errorf("stored %v, alive %v, revokes %d", ok, s.iss.Local.Alive(sid), s.iss.Local.Revokes.Load())
	}
	if want := "Signed out of " + s.test.Issuer + "\n"; s.stdout.String() != want || s.stderr.String() != "" {
		t.Errorf("stdout %q, stderr %q", s.stdout.String(), s.stderr.String())
	}
}

// TestLogout_RevokeHangs: an issuer that never answers the revocation
// does not keep logout from removing the sign-in; the wait is bounded
// (10 s by default) and the failure is one warning.
func TestLogout_RevokeHangs(t *testing.T) {
	if revokeBudget != 10*time.Second {
		t.Errorf("revokeBudget %v, want 10s", revokeBudget)
	}
	s := newStand(t)
	s.signIn()
	s.iss.Local.RevokeHang.Store(true)
	a := s.app()
	a.RevokeTimeout = 50 * time.Millisecond
	done := make(chan int, 1)
	go func() { done <- a.Run(t.Context(), []string{"logout", "--contour", "test"}) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, s.stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("logout still waits on the revocation")
	}
	if _, ok := s.store.get(s.test.Issuer); ok || !strings.Contains(s.stderr.String(), "could not revoke the sign-in") {
		t.Errorf("stored %v, stderr %q", ok, s.stderr.String())
	}
}

// TestLogout_Cases: not signed in is no error; an unreadable entry is
// removed unrevoked; a failed revoke still removes and warns; a keychain
// that fails is an error (L7, AC10).
func TestLogout_Cases(t *testing.T) {
	for _, tt := range []struct {
		name    string
		setup   func(*stand)
		code    int
		stdout  string
		stderr  string
		revokes int32
		stored  bool
	}{
		{name: "not signed in", setup: func(*stand) {}, stdout: "Not signed in to ISS\n"},
		{name: "unreadable entry", setup: func(s *stand) {
			s.signIn()
			s.store.loadErr = auth.ErrUnreadable
		}, stdout: "Signed out of ISS\n"},
		{name: "revoke fails", setup: func(s *stand) {
			s.signIn()
			s.iss.Local.RevokeStatus.Store(http.StatusServiceUnavailable)
		}, stdout: "Signed out of ISS\n", stderr: "could not revoke the sign-in", revokes: 0},
		{name: "keychain down", setup: func(s *stand) {
			s.signIn()
			s.store.loadErr = errors.New("keychain locked")
		}, code: 1, stderr: "keychain locked", stored: true},
		{name: "newer entry kept", setup: func(s *stand) {
			s.signIn()
			s.store.loadErr = auth.ErrNewerLogin
		}, code: 1, stderr: auth.ErrNewerLogin.Error(), stored: true},
		{name: "delete fails", setup: func(s *stand) {
			s.signIn()
			s.store.deleteErr = errors.New("keychain locked")
		}, code: 1, stderr: "could not remove the stored sign-in: keychain locked", revokes: 1, stored: true},
		{name: "unknown contour", setup: func(s *stand) { s.signIn() }, code: 1, stderr: "unknown contour", stored: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			tt.setup(s)
			args := []string{"logout"}
			if tt.name == "unknown contour" {
				args = append(args, "--contour", "moon")
			}
			if code := s.app().Run(t.Context(), args); code != tt.code {
				t.Fatalf("exit %d, want %d: %s", code, tt.code, s.stderr.String())
			}
			if want := strings.ReplaceAll(tt.stdout, "ISS", s.test.Issuer); s.stdout.String() != want {
				t.Errorf("stdout %q, want %q", s.stdout.String(), want)
			}
			if !strings.Contains(s.stderr.String(), tt.stderr) || (tt.stderr == "" && s.stderr.String() != "") {
				t.Errorf("stderr %q, want %q", s.stderr.String(), tt.stderr)
			}
			if r := s.iss.Local.Revokes.Load(); r != tt.revokes {
				t.Errorf("revokes %d, want %d", r, tt.revokes)
			}
			s.store.loadErr = nil
			if _, ok := s.store.get(s.test.Issuer); ok != tt.stored {
				t.Errorf("stored %v, want %v", ok, tt.stored)
			}
		})
	}
}
