package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// testKey is the DPoP key of the test logins.
var testKey = NewKey()

// testRealm is the realm of the fake issuer, with the proofs of testKey.
func testRealm(iss *testutil.Issuer) Realm {
	return Realm{Contour: Contour{Name: "test", Issuer: iss.URL()}, HTTP: iss.Client()}.WithKey(testKey)
}

// browser plays the user's browser: it opens the sign-in URL, follows the
// issuer's redirect to the loopback callback and keeps what it saw.
type browser struct {
	t    *testing.T
	mu   sync.Mutex
	urls []string // every URL it requested
	page string   // the callback page
	done chan struct{}
}

func newBrowser(t *testing.T) *browser { return &browser{t: t, done: make(chan struct{})} }

// open is LoginOptions.Open: the browser loads the page in the background.
func (b *browser) open(u string) error {
	go func() {
		defer close(b.done)
		hc := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			b.mu.Lock()
			b.urls = append(b.urls, req.URL.String())
			b.mu.Unlock()
			return nil
		}}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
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

// callbackURL is the redirect URI and the state of the sign-in URL u.
func callbackURL(t *testing.T, u string) (redirect, state string) {
	t.Helper()
	p, err := url.Parse(u)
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
