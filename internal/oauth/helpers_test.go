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

// loopbackPage matches the URL of the loopback sign-in page, alone on a line.
var loopbackPage = regexp.MustCompile(`(?m)(^|\s)http://127\.0\.0\.1:\d+/$`)

// testRealm is the realm of the fake issuer.
func testRealm(iss *testutil.Issuer) Realm {
	return Realm{Contour: Contour{Name: "test", Issuer: iss.URL()}, HTTP: iss.Client()}
}

// browser plays the user's browser: it opens the loopback sign-in page,
// clicks the link of one choice, follows the issuer's redirect to the
// callback and keeps what it saw.
type browser struct {
	t      *testing.T
	pick   IDP // the choice it clicks; the zero value is EmailPassword
	mu     sync.Mutex
	opened string   // the URL it was asked to open
	urls   []string // every redirect it followed
	page   string   // the callback page
	done   chan struct{}
}

func newBrowser(t *testing.T) *browser { return &browser{t: t, done: make(chan struct{})} }

// open is LoginOptions.Open: the browser loads the page in the background.
func (b *browser) open(u string) error {
	b.mu.Lock()
	b.opened = u
	b.mu.Unlock()
	go func() {
		defer close(b.done)
		hc := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			b.mu.Lock()
			b.urls = append(b.urls, req.URL.String())
			b.mu.Unlock()
			return nil
		}}
		link, ok := linkOf(b.t, signInLinks(b.t, u), b.pick)
		if !ok {
			return
		}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, link, nil)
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

// signInLinks loads the sign-in page at pageURL and returns its links.
func signInLinks(t *testing.T, pageURL string) []testutil.PageLink {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, pageURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("GET %s: %v", pageURL, err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET %s: %d", pageURL, resp.StatusCode)
	}
	return testutil.PageLinks(string(body))
}

// linkOf is the link of the choice idp: the one whose kc_idp_hint is its
// alias, or that has none for EmailPassword.
func linkOf(t *testing.T, links []testutil.PageLink, idp IDP) (string, bool) {
	t.Helper()
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil {
			t.Fatal(err)
		}
		if u.Query().Get("kc_idp_hint") == string(idp) {
			return l.URL, true
		}
	}
	t.Errorf("no link for %q among %v", idp, links)
	return "", false
}

// callbackURL is the redirect URI and the state of the login whose sign-in
// page is at pageURL, read from the link of the email choice.
func callbackURL(t *testing.T, pageURL string) (redirect, state string) {
	t.Helper()
	link, ok := linkOf(t, signInLinks(t, pageURL), EmailPassword)
	if !ok {
		return "", ""
	}
	p, err := url.Parse(link)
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
