package oauth

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// pendingLogin is a login whose browser does nothing: the test plays the
// user against the loopback sign-in page.
type pendingLogin struct {
	iss  *testutil.Issuer
	page string // the URL the login asked the browser to open
	res  chan loginResult
}

type loginResult struct {
	tokens Tokens
	err    error
}

// startLogin starts a login of realm and returns once the page is open.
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

// hostPort is the host:port of the loopback page.
func (p *pendingLogin) hostPort(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(p.page)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// complete clicks the email choice, lets the issuer redirect to the
// callback and returns the login's result.
func (p *pendingLogin) complete(t *testing.T) Tokens {
	t.Helper()
	link, ok := linkOf(t, signInLinks(t, p.page), EmailPassword)
	if !ok {
		t.FailNow()
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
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

// TestSignInPage_Choices (C2, R22, R23): the page has one link per choice,
// in order, each to the issuer's authorization endpoint with the login's one
// state and PKCE S256 challenge, plus the provider's kc_idp_hint, and none
// for the email choice.
func TestSignInPage_Choices(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	resp := do(t, http.MethodGet, p.page, "")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Sign in to emma (test)") {
		t.Errorf("status %d, page:\n%s", resp.StatusCode, body)
	}
	links := testutil.PageLinks(string(body))
	want := []struct{ label, hint string }{
		{"Google", "google"}, {"GitHub", "github"}, {"Microsoft", "microsoft"}, {"Email and password", ""},
	}
	if len(links) != len(want) {
		t.Fatalf("%d links, want %d: %v", len(links), len(want), links)
	}
	known := []string{"client_id", "response_type", "scope", "code_challenge", "code_challenge_method", "state", "redirect_uri", "kc_idp_hint"}
	var state, challenge string
	for i, w := range want {
		u, err := url.Parse(links[i].URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if links[i].Label != w.label || u.Scheme+"://"+u.Host+u.Path != iss.URL()+authPath {
			t.Errorf("link %d: %+v", i, links[i])
		}
		hint, has := q["kc_idp_hint"]
		if (w.hint == "") == has || has && (len(hint) != 1 || hint[0] != w.hint) {
			t.Errorf("%s: kc_idp_hint %v, want %q", w.label, hint, w.hint)
		}
		for k := range q {
			if !slices.Contains(known, k) {
				t.Errorf("%s: unexpected parameter %s", w.label, k)
			}
		}
		if q.Get("client_id") != ClientID || q.Get("response_type") != "code" || q.Get("scope") != "openid offline_access" ||
			q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 ||
			q.Get("redirect_uri") != "http://"+p.hostPort(t)+"/callback" {
			t.Errorf("%s: query %v", w.label, q)
		}
		if i == 0 {
			state, challenge = q.Get("state"), q.Get("code_challenge")
		}
		if q.Get("state") == "" || q.Get("state") != state || q.Get("code_challenge") != challenge {
			t.Errorf("%s: state %q, challenge %q; the first link has %q, %q", w.label, q.Get("state"), q.Get("code_challenge"), state, challenge)
		}
	}
}

// TestSignInPage_Headers: the page is HTML that no cache keeps, no frame
// shows and no script runs in.
func TestSignInPage_Headers(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	resp := do(t, http.MethodGet, p.page, "")
	_ = resp.Body.Close()
	for h, want := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-store",
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'",
		"X-Frame-Options":         "DENY",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
}

// TestSignInPage_Escaping: the contour name is data of the page, not markup.
func TestSignInPage_Escaping(t *testing.T) {
	iss := testutil.NewIssuer(t)
	r := testRealm(iss)
	r.Contour.Name = "<script>alert(1)</script>"
	p := startLogin(t, iss, r)
	resp := do(t, http.MethodGet, p.page, "")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(body), "<script>") || !strings.Contains(string(body), "&lt;script&gt;") {
		t.Errorf("page:\n%s", body)
	}
}

// TestSignInPage_HostMismatch (R19): a request whose Host is not the
// listener's 127.0.0.1:port is 400, on the page and on the callback, even
// with the right state; it does not use up the login.
func TestSignInPage_HostMismatch(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	_, state := callbackURL(t, p.page)
	base := strings.TrimSuffix(p.page, "/")
	for _, host := range []string{"localhost:" + strings.Split(p.hostPort(t), ":")[1], "evil.example", "127.0.0.1", "127.0.0.1:1"} {
		for _, path := range []string{"/", "/callback?state=" + state + "&code=c"} {
			if s := status(t, http.MethodGet, base+path, host); s != http.StatusBadRequest {
				t.Errorf("Host %s, GET %s: %d", host, path, s)
			}
		}
	}
	p.complete(t)
	if iss.Local.CodeGrants.Load() != 1 {
		t.Errorf("code grants %d", iss.Local.CodeGrants.Load())
	}
}

// TestSignInPage_Routes: the page is GET / only and the callback GET
// /callback only; anything else is 404 and changes nothing.
func TestSignInPage_Routes(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	_, state := callbackURL(t, p.page)
	base := strings.TrimSuffix(p.page, "/")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/favicon.ico"},
		{http.MethodGet, "/index.html"},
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

// TestSignInPage_Reload (R6, R31): after a choice that does not come back
// (the user cancels at the identity provider), the page loads again with the
// same links, another choice can be made, and the login still ends with the
// one callback.
func TestSignInPage_Reload(t *testing.T) {
	iss := testutil.NewIssuer(t)
	p := startLogin(t, iss, testRealm(iss))
	first := signInLinks(t, p.page)
	for _, idp := range []IdP{Google, GitHub} {
		link, _ := linkOf(t, first, idp)
		resp := do(t, http.MethodGet, link, "") // the redirect to the callback is not followed
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound || iss.Local.LastAuthorize().Get("kc_idp_hint") != string(idp) {
			t.Errorf("%s: status %d, hint %q at the issuer", idp, resp.StatusCode, iss.Local.LastAuthorize().Get("kc_idp_hint"))
		}
		if again := signInLinks(t, p.page); !slices.Equal(again, first) {
			t.Fatalf("after %s the page shows %v, before %v", idp, again, first)
		}
	}
	p.complete(t)
	if iss.Local.CodeGrants.Load() != 1 || iss.Local.LastAuthorize().Has("kc_idp_hint") {
		t.Errorf("code grants %d, last hint %v", iss.Local.CodeGrants.Load(), iss.Local.LastAuthorize())
	}
}

// TestLogin_EachChoice: a login signs in through every choice, and the issuer
// sees that choice's hint.
func TestLogin_EachChoice(t *testing.T) {
	for _, c := range SignInChoices {
		t.Run(c.Label, func(t *testing.T) {
			iss := testutil.NewIssuer(t)
			b := newBrowser(t)
			b.pick = c.IdP
			tok, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: b.open, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
			if err != nil || tok.Refresh == "" {
				t.Fatalf("Login: %v", err)
			}
			q := iss.Local.LastAuthorize()
			if q.Get("kc_idp_hint") != string(c.IdP) || q.Has("kc_idp_hint") == (c.IdP == EmailPassword) {
				t.Errorf("hint at the issuer: %v", q)
			}
		})
	}
}
