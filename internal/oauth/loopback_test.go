package oauth

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// pendingLogin is a login whose browser does nothing: the test plays the
// portal and the issuer against the loopback server.
type pendingLogin struct {
	iss  *testutil.Issuer
	page string // the sign-in URL the login asked the browser to open
	res  chan loginResult
}

type loginResult struct {
	tokens Tokens
	err    error
}

// startLogin starts a login of realm and returns once the sign-in URL is open.
func startLogin(t *testing.T, iss *testutil.Issuer, r Realm) *pendingLogin {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	opened := make(chan string, 1)
	p := &pendingLogin{iss: iss, res: make(chan loginResult, 1)}
	go func() {
		tok, err := r.Login(ctx, LoginOptions{
			Open: func(u string) error { opened <- u; return nil }, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
		p.res <- loginResult{tok, err}
	}()
	t.Cleanup(func() { cancel(); <-p.res })
	select {
	case p.page = <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the login never opened the page")
	}
	return p
}

// callback is the loopback callback URL of the login (its redirect URI).
func (p *pendingLogin) callback(t *testing.T) (redirect, state string) {
	t.Helper()
	return callbackURL(t, p.page)
}

// complete plays the portal's redirect to the issuer, lets the issuer
// redirect to the callback and returns the login's result.
func (p *pendingLogin) complete(t *testing.T) Tokens {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, nextOf(t, p.page), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("clicking the link: %v", err)
	}
	_ = resp.Body.Close()
	select {
	case r := <-p.res:
		p.res <- r // for the cleanup
		if r.err != nil {
			t.Fatalf("Login: %v", r.err)
		}
		return r.tokens
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
	return Tokens{}
}

// do sends a request to u with the Host header host ("" keeps u's) and
// returns the response; the caller reads and closes the body.
func do(t *testing.T, method, u, host string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, u, nil)
	if host != "" {
		req.Host = host
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	return resp
}

// status is the status of the request.
func status(t *testing.T, method, u, host string) int {
	t.Helper()
	resp := do(t, method, u, host)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestLoopback_HostMismatch (R19): a request whose Host is not the
// listener's 127.0.0.1:port is 400 on the callback, even with the right
// state; it does not use up the login.
func TestLoopback_HostMismatch(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	redirect, state := p.callback(t)
	u, err := url.Parse(redirect)
	if err != nil {
		t.Fatal(err)
	}
	port := strings.Split(u.Host, ":")[1]
	for _, host := range []string{"localhost:" + port, "evil.example", "127.0.0.1", "127.0.0.1:1"} {
		if s := status(t, http.MethodGet, redirect+"?state="+state+"&code=c", host); s != http.StatusBadRequest {
			t.Errorf("Host %s, GET /callback: %d", host, s)
		}
	}
	p.complete(t)
	if iss.Local.CodeGrants.Load() != 1 {
		t.Errorf("code grants %d", iss.Local.CodeGrants.Load())
	}
}

// TestLoopback_Routes: the loopback server answers GET /callback only; the
// old sign-in page at / is gone, and any other path or method is 404 and
// changes nothing.
func TestLoopback_Routes(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	redirect, state := p.callback(t)
	base := strings.TrimSuffix(redirect, "/callback")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/index.html"},
		{http.MethodGet, "/favicon.ico"},
		{http.MethodGet, "/callback/"},
		{http.MethodPost, "/"},
		{http.MethodDelete, "/"},
		{http.MethodPost, "/callback?state=" + state + "&code=c"},
	} {
		if s := status(t, tc.method, base+tc.path, ""); s != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", tc.method, tc.path, s)
		}
	}
	p.complete(t)
	if iss.Local.CodeGrants.Load() != 1 {
		t.Errorf("code grants %d", iss.Local.CodeGrants.Load())
	}
}

// TestLogin_NoPortalURL: a contour without a portal URL cannot sign in: a
// USAGE error before a listener is opened or a browser asked.
func TestLogin_NoPortalURL(t *testing.T) {
	iss := testutil.NewIssuer(t)
	r := testRealm(iss)
	r.Contour.PortalURL = ""
	opened := false
	_, err := r.Login(context.Background(), LoginOptions{
		Open: func(string) error { opened = true; return nil }, Out: &bytes.Buffer{}, Timeout: time.Second})
	if errclass.Of(err) != errclass.Usage || !strings.Contains(err.Error(), `contour "test" has no portal URL`) || opened {
		t.Errorf("Login: %v, opened %v", err, opened)
	}
}
