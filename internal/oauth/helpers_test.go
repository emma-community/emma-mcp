package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// testPortal is the portal URL of the fake contour: nothing listens there, a
// test browser never loads it.
const testPortal = "https://portal.test.emma.ms"

// signInLine matches the sign-in URL of a login, alone on a line.
var signInLine = regexp.MustCompile(`(?m)^  (\S+)$`)

// testKey is the DPoP key of the test logins.
var testKey = NewKey()

// testRealm is the realm of the fake issuer, with the proofs of testKey.
func testRealm(iss *testutil.Issuer) Realm {
	return Realm{Contour: Contour{Name: "test", Issuer: iss.URL(), PortalURL: testPortal}, HTTP: iss.Client()}.WithKey(testKey)
}

// nextOf is the authorization request a sign-in URL carries: the URL is the
// portal's /auth/signin and has the one parameter mcp_next.
func nextOf(t *testing.T, signIn string) string {
	t.Helper()
	u, err := url.Parse(signIn)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host != testPortal || u.Path != "/auth/signin" || len(u.Query()) != 1 || len(u.Query()["mcp_next"]) != 1 {
		t.Fatalf("sign-in URL %q: want %s/auth/signin with the one parameter mcp_next", signIn, testPortal)
	}
	return u.Query().Get("mcp_next")
}

// browser plays the user's browser: the portal has signed the user in, so it
// follows the mcp_next of the sign-in URL to the issuer, follows the
// issuer's redirect to the callback and keeps what it saw.
type browser struct {
	t      *testing.T
	mu     sync.Mutex
	opened string   // the URL it was asked to open
	urls   []string // every redirect it followed
	page   string   // the callback page
	done   chan struct{}
}

func newBrowser(t *testing.T) *browser { return &browser{t: t, done: make(chan struct{})} }

// open is LoginOptions.Open: the browser follows mcp_next in the background.
func (b *browser) open(u string) error {
	b.mu.Lock()
	b.opened = u
	b.mu.Unlock()
	next := nextOf(b.t, u)
	go func() {
		defer close(b.done)
		hc := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			b.mu.Lock()
			b.urls = append(b.urls, req.URL.String())
			b.mu.Unlock()
			return nil
		}}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, next, nil)
		resp, err := hc.Do(req)
		if err != nil {
			b.t.Errorf("browser: %v", err)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		b.mu.Lock()
		b.page = string(body)
		b.mu.Unlock()
	}()
	return nil
}

// code is the code the issuer sent to the callback, "" when none.
func (b *browser) code() string {
	<-b.done
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.urls {
		if u, err := url.Parse(s); err == nil && u.Query().Get("code") != "" {
			return u.Query().Get("code")
		}
	}
	return ""
}

// callbackURL is the redirect URI and the state of the login whose sign-in
// URL is signIn, read from the authorization request it carries.
func callbackURL(t *testing.T, signIn string) (redirect, state string) {
	t.Helper()
	p, err := url.Parse(nextOf(t, signIn))
	if err != nil {
		t.Fatal(err)
	}
	return p.Query().Get("redirect_uri"), p.Query().Get("state")
}

// get requests u and returns its status.
func get(t *testing.T, u string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// newCallbackServer serves cb on a loopback port and returns its URL.
func newCallbackServer(t *testing.T, cb *callback) string {
	t.Helper()
	srv := httptest.NewServer(cb)
	t.Cleanup(srv.Close)
	return srv.URL
}

// noSecrets fails when out shows any of the secrets.
func noSecrets(t *testing.T, out string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(out, s) {
			t.Errorf("the output shows a secret (%d chars)", len(s))
		}
	}
}
