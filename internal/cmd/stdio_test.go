package cmd

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/server"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// testKey is the DPoP key of the test sessions.
var testKey = oauth.NewKey()

// memStore is an in-memory keychain; loadErr, saveErr and deleteErr, when
// set, are what its calls answer instead (deleteErr also for taking a
// login back out: DeleteIfSession, ReplaceIfSession). lockAfterSave, when set, becomes
// all three once a save succeeds: a keychain that locks right after a
// login was written.
type memStore struct {
	mu                          sync.Mutex
	m                           map[string]auth.Session
	loadErr, saveErr, deleteErr error
	lockAfterSave               error
}

func newMemStore() *memStore { return &memStore{m: map[string]auth.Session{}} }

func (s *memStore) Load(issuer string) (auth.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return auth.Session{}, s.loadErr
	}
	v, ok := s.m[issuer]
	if !ok {
		return auth.Session{}, auth.ErrNotSignedIn
	}
	return v, nil
}

func (s *memStore) Save(issuer string, v auth.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.m[issuer] = v
	if s.lockAfterSave != nil {
		s.loadErr, s.saveErr, s.deleteErr = s.lockAfterSave, s.lockAfterSave, s.lockAfterSave
	}
	return nil
}

func (s *memStore) SaveIfSession(issuer string, v auth.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	cur, ok := s.m[issuer]
	switch {
	case !ok:
		return auth.ErrNotSignedIn
	case cur.SID != v.SID:
		return auth.ErrOtherLogin
	}
	s.m[issuer] = v
	return nil
}

func (s *memStore) Delete(issuer string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteErr != nil {
		return s.deleteErr
	}
	if _, ok := s.m[issuer]; !ok {
		return auth.ErrNotSignedIn
	}
	delete(s.m, issuer)
	return nil
}

func (s *memStore) DeleteIfSession(issuer string, v auth.Session) error {
	return s.ifSession(issuer, v, func() { delete(s.m, issuer) })
}

func (s *memStore) ReplaceIfSession(issuer string, v, prev auth.Session) error {
	return s.ifSession(issuer, v, func() { s.m[issuer] = prev })
}

// ifSession runs op, holding the lock, only when the entry of issuer is v.
func (s *memStore) ifSession(issuer string, v auth.Session, op func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteErr != nil {
		return s.deleteErr
	}
	cur, ok := s.m[issuer]
	switch {
	case !ok:
		return auth.ErrNotSignedIn
	case cur != v:
		return auth.ErrOtherLogin
	}
	op()
	return nil
}

func (s *memStore) Sessions(issuer string) []auth.Session {
	if v, err := s.Load(issuer); err == nil {
		return []auth.Session{v}
	}
	return nil
}

func (s *memStore) get(issuer string) (auth.Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[issuer]
	return v, ok
}

// stand is a fake issuer and gateway behind contour "test" (also the
// default contour), a second contour "other" with no sign-in, an in-memory
// keychain and a config file.
type stand struct {
	t      *testing.T
	iss    *testutil.Issuer
	g      *testutil.Gateway
	store  *memStore
	test   oauth.Contour
	other  oauth.Contour
	env    map[string]string
	stdout *syncBuffer
	stderr *syncBuffer
}

func newStand(t *testing.T) *stand {
	t.Helper()
	iss := testutil.NewIssuer(t)
	g := testutil.NewGateway(t)
	iss.Company = g.Company
	g.Accept = iss.Local.Issued
	return &stand{
		t: t, iss: iss, g: g, store: newMemStore(),
		test:   oauth.Contour{Name: "test", Issuer: iss.URL(), APIURL: g.BaseURL(), PortalURL: testPortal},
		other:  oauth.Contour{Name: "other", Issuer: iss.URL() + "-other", APIURL: g.BaseURL(), PortalURL: testPortal},
		env:    map[string]string{"EMMA_CONFIG": filepath.Join(t.TempDir(), "none.yaml")},
		stdout: &syncBuffer{}, stderr: &syncBuffer{},
	}
}

// lookup is App.Contour: "" and "test" are the fake, "other" its twin,
// any other name the real lookup.
func (s *stand) lookup(name string) (oauth.Contour, error) {
	switch name {
	case "", "test":
		return s.test, nil
	case "other":
		return s.other, nil
	}
	return oauth.LookupContour(name)
}

func (s *stand) app() *App {
	return &App{
		Stdin: strings.NewReader(""), Stdout: s.stdout, Stderr: s.stderr, Getenv: env(s.env),
		HTTPClient: http.DefaultClient, Store: s.store, Contour: s.lookup,
	}
}

// config writes the config file: its contexts as YAML, the first current.
func (s *stand) config(yaml string) {
	s.t.Helper()
	p := filepath.Join(s.t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.env["EMMA_CONFIG"] = p
}

// signIn stores a live session for contour "test" and returns its sid.
func (s *stand) signIn() string {
	rt, sid := s.iss.Local.NewSession(testKey.Thumbprint())
	_ = s.store.Save(s.test.Issuer, auth.Session{RefreshToken: rt, SID: sid, Key: testKey})
	return sid
}

// call connects a client to srv and calls tool, returning its text and
// whether it is an error.
func call(t *testing.T, srv *mcp.Server, tool string) (string, bool) {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	var text []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text = append(text, tc.Text)
		}
	}
	return strings.Join(text, "\n"), res.IsError
}

const (
	credsContext = `current-context: creds
contexts:
  - name: creds
    contour: test
    client-id: ctx-client
    client-secret: ctx-secret
  - name: bare
    contour: test
    client-id: ""
    client-secret: ""
`
	bareContext = `current-context: bare
contexts:
  - name: bare
    contour: test
    client-id: ""
    client-secret: ""
`
)

// TestStdioIdentity: whom stdio acts as, the first row that applies (L4,
// AC4), and the contour of the sign-in (L6).
func TestStdioIdentity(t *testing.T) {
	keychainDown := errors.New("keychain locked")
	for _, tt := range []struct {
		name     string
		config   string
		env      map[string]string
		in       stdioInputs
		signedIn bool
		loadErr  error
		// want is "service <client id>", "user" or "signed out <contour>".
		want string
		note string
	}{
		{name: "1 env client id wins over a login", config: credsContext, env: map[string]string{"EMMA_CLIENT_ID": "env-client"},
			signedIn: true, want: "service env-client"},
		{name: "1 env secret alone wins over a login", config: bareContext, env: map[string]string{"EMMA_CLIENT_SECRET": "s"},
			signedIn: true, want: "service "},
		{name: "1 env and context fields mix", config: credsContext, env: map[string]string{"EMMA_CLIENT_SECRET": "s"},
			signedIn: true, want: "service ctx-client"},
		{name: "2 --context wins over a login", config: credsContext, in: stdioInputs{context: "creds"}, signedIn: true,
			want: "service ctx-client"},
		{name: "2 --context without credentials is still the service app", config: credsContext, in: stdioInputs{context: "bare"},
			signedIn: true, want: "service "},
		{name: "2 EMMA_CONTEXT wins over a login", config: credsContext, env: map[string]string{"EMMA_CONTEXT": "creds"},
			signedIn: true, want: "service ctx-client"},
		{name: "3 a login wins over context credentials", config: credsContext, signedIn: true, want: "user"},
		{name: "3 a login with no config file", signedIn: true, want: "user"},
		{name: "4 context credentials without a login", config: credsContext, want: "service ctx-client"},
		{name: "5 nothing: signed out", config: bareContext, want: "signed out test"},
		{name: "5 no config file: signed out", want: "signed out test"},
		{name: "keychain error falls to row 4", config: credsContext, signedIn: true, loadErr: keychainDown,
			want: "service ctx-client", note: "no usable stored login for " + "ISS" + ": keychain locked"},
		{name: "keychain error falls to row 5", config: bareContext, signedIn: true, loadErr: keychainDown,
			want: "signed out test", note: "keychain locked"},
		{name: "unreadable entry falls through", config: credsContext, loadErr: auth.ErrUnreadable,
			want: "service ctx-client", note: auth.ErrUnreadable.Error() + ": run `emma-mcp login --contour test`"},
		{name: "newer entry falls through", config: bareContext, loadErr: auth.ErrNewerLogin,
			want: "signed out test", note: auth.ErrNewerLogin.Error() + ": update emma-mcp to use the login of contour test"},
		{name: "--contour on the context's contour without a login", config: credsContext, in: stdioInputs{contour: "test"},
			want: "service ctx-client"},
		{name: "--contour without a login there", config: bareContext, signedIn: true, in: stdioInputs{contour: "other"},
			want: "signed out other"},
		{name: "a non-standard context contour is the service app", config: "current-context: x\ncontexts:\n  - name: x\n    contour: lab\n",
			signedIn: true, want: "service "},
		// L6: the API URL decides the context's contour before its contour
		// field, so a login on the default contour is not this context's.
		{name: "api-url of dev: a login on the default contour is not taken", signedIn: true,
			config: "current-context: x\ncontexts:\n  - name: x\n    api-url: https://api.dev.emma.ms/external\n    client-id: c\n    client-secret: s\n",
			want:   "service c"},
		{name: "api-url of dev without credentials: signed out of dev", signedIn: true,
			config: "current-context: x\ncontexts:\n  - name: x\n    api-url: https://api.dev.emma.ms/external\n",
			want:   "signed out dev"},
		{name: "EMMA_API_URL of dev: signed out of dev", config: bareContext, signedIn: true,
			env: map[string]string{"EMMA_API_URL": "https://api.dev.emma.ms/external"}, want: "signed out dev"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			if tt.config != "" {
				s.config(tt.config)
			}
			for k, v := range tt.env {
				s.env[k] = v
			}
			if tt.signedIn {
				s.signIn()
			}
			s.store.loadErr = tt.loadErr
			id, err := s.app().stdioIdentity(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			switch {
			case id.user == nil:
				got = "service " + id.service.ClientID
			case id.user.signedIn:
				got = "user"
			default:
				got = "signed out " + id.user.contour.Name
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			note := strings.ReplaceAll(tt.note, "ISS", s.test.Issuer)
			switch errOut := s.stderr.String(); {
			case note == "" && errOut != "":
				t.Errorf("stderr %q, want nothing", errOut)
			case note != "" && strings.Count(errOut, "\n") != 1:
				t.Errorf("stderr %q, want one line", errOut)
			case !strings.Contains(errOut, note):
				t.Errorf("stderr %q lacks %q", errOut, note)
			}
		})
	}
}

// TestStdioIdentity_Errors: a contour flag that names no contour, and a
// config the identity cannot be read from.
func TestStdioIdentity_Errors(t *testing.T) {
	s := newStand(t)
	if _, err := s.app().stdioIdentity(stdioInputs{contour: "moon"}); errclass.Of(err) != errclass.Usage ||
		!strings.Contains(err.Error(), `unknown contour "moon"`) {
		t.Errorf("unknown --contour: %v", err)
	}
	s.config("current-context: gone\ncontexts: []\n")
	if _, err := s.app().stdioIdentity(stdioInputs{}); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("missing current context: %v", err)
	}
	if code := s.app().Run(t.Context(), []string{"stdio", "--contour", "moon"}); code != 1 {
		t.Errorf("stdio --contour moon: exit %d", code)
	}
}

// TestStdioIdentity_ContourElsewhere: with --contour and no login there,
// the current context's service app runs only where it connects to that
// contour: by its API URL when set (a file's or EMMA_API_URL), else by its
// contour. Anywhere else is a USAGE error naming both, never a silent switch
// of contour (L4 row 4).
func TestStdioIdentity_ContourElsewhere(t *testing.T) {
	const devAPI = "current-context: x\ncontexts:\n  - name: x\n    api-url: https://api.dev.emma.ms/external/\n" +
		"    client-id: c\n    client-secret: s\n"
	for _, tt := range []struct {
		name, config, contour string
		env                   map[string]string
		noLogin               bool
		// want is "service" or a part of the USAGE error.
		want string
	}{
		{name: "context on another contour", config: credsContext, contour: "other",
			want: "--contour other: no usable sign-in to other, and the current context creds is on test; " +
				"run `emma-mcp login --contour other` or pass --context"},
		{name: "context on a non-standard contour", contour: "other",
			config: "current-context: x\ncontexts:\n  - name: x\n    contour: lab\n    client-id: c\n    client-secret: s\n",
			want:   "the current context x is on lab;"},
		{name: "api-url of dev, --contour prod", config: devAPI, contour: "prod",
			want: "--contour prod: no usable sign-in to prod, and the current context x is on dev;"},
		{name: "api-url of dev, --contour dev", config: devAPI, contour: "dev", want: "service"},
		{name: "api-url wins over the contour field", contour: "other",
			config: "current-context: x\ncontexts:\n  - name: x\n    contour: test\n    api-url: https://api.dev.emma.ms/external\n" +
				"    client-id: c\n    client-secret: s\n",
			want: "the current context x is on dev;"},
		{name: "contour field equals --contour, api-url is dev", contour: "test", noLogin: true,
			config: "current-context: x\ncontexts:\n  - name: x\n    contour: test\n    api-url: https://api.dev.emma.ms/external\n" +
				"    client-id: c\n    client-secret: s\n",
			want: "--contour test: no usable sign-in to test, and the current context x is on dev;"},
		{name: "EMMA_API_URL of dev, --contour prod", config: credsContext, contour: "prod",
			env:  map[string]string{"EMMA_API_URL": "https://api.dev.emma.ms/external"},
			want: "the current context creds is on dev;"},
		{name: "EMMA_API_URL of dev, --contour dev", config: credsContext, contour: "dev",
			env: map[string]string{"EMMA_API_URL": "https://api.dev.emma.ms/external"}, want: "service"},
		{name: "custom api-url", config: credsContext, contour: "prod",
			env:  map[string]string{"EMMA_API_URL": "https://example.test/api"},
			want: "the current context creds uses the custom API URL https://example.test/api;"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			s.config(tt.config)
			for k, v := range tt.env {
				s.env[k] = v
			}
			if !tt.noLogin {
				s.signIn() // on "test" only
			}
			id, err := s.app().stdioIdentity(stdioInputs{contour: tt.contour})
			if tt.want == "service" {
				if err != nil || id.user != nil || id.service.ClientID == "" {
					t.Errorf("got %+v, %v; want the context's service app", id, err)
				}
				return
			}
			if errclass.Of(err) != errclass.Usage || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want USAGE with %q", err, tt.want)
			}
		})
	}
}

// TestStdioServer_User: signed in, stdio acts as the user, says so once on
// stderr, and its tools call the API with the user's token.
func TestStdioServer_User(t *testing.T) {
	s := newStand(t)
	s.signIn()
	srv, err := s.app().stdioServer(t.Context(), stdioInputs{}, server.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := "emma-mcp: acting as " + testutil.UserEmail + " (" + s.test.Issuer + ")\n"
	if got := s.stderr.String(); got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
	text, isErr := call(t, srv, "emma_whoami")
	if isErr || !strings.Contains(text, testutil.UserEmail) || strings.Contains(text, "mcp:") {
		t.Errorf("whoami: %v %s", isErr, text)
	}
	if s.iss.Local.Refreshes.Load() != 1 {
		t.Errorf("refreshes %d, want 1 (the startup check, kept for the call)", s.iss.Local.Refreshes.Load())
	}
}

// TestStdioServer_Service: the service app is named once on stderr.
func TestStdioServer_Service(t *testing.T) {
	for _, tt := range []struct{ config, want string }{
		{credsContext, "emma-mcp: acting as service app ctx-client\n"},
		{"current-context: x\ncontexts:\n  - name: x\n    contour: lab\n", "emma-mcp: acting as service app (no client id set)\n"},
	} {
		s := newStand(t)
		s.config(tt.config)
		if _, err := s.app().stdioServer(t.Context(), stdioInputs{}, server.Options{}); err != nil {
			t.Fatal(err)
		}
		if got := s.stderr.String(); got != tt.want {
			t.Errorf("stderr %q, want %q", got, tt.want)
		}
	}
}

// TestStdioServer_SignedOut: not signed in, stdio still serves; every call
// says how to sign in (C1, AC8), and a later login works without a restart
// (AC6).
func TestStdioServer_SignedOut(t *testing.T) {
	s := newStand(t)
	s.config(bareContext)
	srv, err := s.app().stdioServer(t.Context(), stdioInputs{}, server.Options{})
	if err != nil {
		t.Fatal(err)
	}
	note := s.stderr.String()
	for _, want := range []string{"not signed in to " + s.test.Issuer, "emma-mcp login --contour test", "EMMA_CLIENT_ID", "EMMA_CLIENT_SECRET"} {
		if !strings.Contains(note, want) {
			t.Errorf("stderr %q lacks %q", note, want)
		}
	}
	if strings.Count(note, "\n") != 1 {
		t.Errorf("stderr %q, want one line", note)
	}
	text, isErr := call(t, srv, "emma_whoami")
	if !isErr || !strings.HasPrefix(text, "AUTH: ") || !strings.Contains(text, "emma-mcp login") {
		t.Errorf("whoami signed out: %v %s", isErr, text)
	}
	s.signIn()
	if text, isErr := call(t, srv, "emma_whoami"); isErr || !strings.Contains(text, testutil.UserEmail) {
		t.Errorf("whoami after login: %v %s", isErr, text)
	}
}

// TestStdioServer_BrokenLogin: a stored login that no longer works still
// starts the server; the note and every call say why (C4, AC8).
func TestStdioServer_BrokenLogin(t *testing.T) {
	for _, tt := range []struct {
		name, config, note, call string
		breakIt                  func(*stand)
	}{
		{name: "session ended", config: bareContext, breakIt: func(s *stand) { s.iss.Local.ExpireSessions() },
			note: "session expired or revoked", call: "AUTH: "},
		{name: "custom API URL", config: "current-context: c\ncontexts:\n  - name: c\n    contour: test\n    api-url: https://api.example.test/external\n",
			breakIt: func(*stand) {}, note: "api.example.test", call: "USAGE: "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(t)
			s.config(tt.config)
			s.signIn()
			tt.breakIt(s)
			srv, err := s.app().stdioServer(t.Context(), stdioInputs{}, server.Options{})
			if err != nil {
				t.Fatal(err)
			}
			note := s.stderr.String()
			if !strings.Contains(note, "acting as the user signed in to "+s.test.Issuer+"; the sign-in does not work now") ||
				!strings.Contains(note, tt.note) {
				t.Errorf("stderr %q lacks %q", note, tt.note)
			}
			if text, isErr := call(t, srv, "emma_whoami"); !isErr || !strings.HasPrefix(text, tt.call) {
				t.Errorf("whoami: %v %s, want %s", isErr, text, tt.call)
			}
		})
	}
}

// TestApp_Defaults: without test hooks the sign-in is kept in the system
// keychain with its file fallback, one store per run (one warning), and
// the contours are the real ones.
func TestApp_Defaults(t *testing.T) {
	a := &App{}
	if _, ok := a.store().(*auth.FallbackStore); !ok || a.store() != a.store() {
		t.Errorf("store %T, the same each time: %v", a.store(), a.store() == a.store())
	}
	if c, err := a.contour("dev"); err != nil || c.Issuer != "https://auth.dev.emma.ms/auth/realms/emma" {
		t.Errorf("contour dev: %+v %v", c, err)
	}
}
