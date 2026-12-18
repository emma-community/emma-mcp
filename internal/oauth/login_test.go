package oauth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestLogin signs in with the code flow and PKCE S256 through the fake
// issuer (C1, AC1) and shows no code or token (AC11).
func TestLogin(t *testing.T) {
	iss := testutil.NewIssuer(t)
	b := newBrowser(t)
	var out bytes.Buffer
	got, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: b.open, Out: &out, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Usable(); err != nil {
		t.Errorf("Usable: %v", err)
	}
	q := iss.Local.LastAuthorize()
	if q.Get("client_id") != ClientID || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "openid offline_access" ||
		!strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") || !strings.HasSuffix(q.Get("redirect_uri"), "/callback") {
		t.Errorf("authorization request %v", q)
	}
	if iss.Local.CodeGrants.Load() != 1 {
		t.Errorf("code grants %d", iss.Local.CodeGrants.Load())
	}
	code := b.code()
	if code == "" || !strings.Contains(b.page, "signed in") {
		t.Errorf("browser page %q, code %v", b.page, code != "")
	}
	text := out.String()
	for _, want := range []string{"open this URL in a browser", b.opened, "the client emma-mcp-local may not be set up on " + iss.URL(), "Waiting for the sign-in (up to 10s)"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	// The opened URL is the portal's sign-in page carrying the issuer's
	// authorization request; it is printed as it is.
	if m := signInLine.FindStringSubmatch(text); m == nil || m[1] != b.opened || !strings.HasPrefix(b.opened, testPortal+"/auth/signin?mcp_next=") {
		t.Errorf("opened %q, output:\n%s", b.opened, text)
	}
	next, err := url.Parse(nextOf(t, b.opened))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := next.Scheme+"://"+next.Host+next.Path, iss.URL()+authPath; got != want ||
		q.Get("state") == "" || q.Get("code_challenge") == "" || next.Query().Get("state") != q.Get("state") {
		t.Errorf("mcp_next %q, issuer saw %v", next, q)
	}
	noSecrets(t, text, code, got.Access, got.Refresh)
	// The listener is closed once Login returns.
	cbURL, err := url.Parse(next.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", cbURL.Host); err == nil {
		_ = c.Close()
		t.Error("the callback listener is still open")
	}
}

// TestLogin_Refused: a denied sign-in or a refused code exchange returns
// an error and no tokens (AC3).
func TestLogin_Refused(t *testing.T) {
	iss := testutil.NewIssuer(t)
	iss.Local.Deny.Store("access_denied")
	_, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: newBrowser(t).open, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "the sign-in was refused: access_denied: the user said no") {
		t.Errorf("deny: %v", err)
	}
	iss.Local.Deny.Store("")
	iss.Local.TokenStatus.Store(400)
	iss.Local.TokenError.Store("invalid_grant")
	_, err = testRealm(iss).Login(context.Background(), LoginOptions{Open: newBrowser(t).open, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
	if err == nil || !strings.HasPrefix(err.Error(), "signing in: ") || !errors.Is(err, ErrInvalidGrant) {
		t.Errorf("exchange: %v", err)
	}
}

// TestLogin_ForgedCallbackFirst is F10: a callback with another state is
// 400 and does not use up the login; the real callback after it signs in.
func TestLogin_ForgedCallbackFirst(t *testing.T) {
	iss := testutil.NewIssuer(t)
	b := newBrowser(t)
	open := func(u string) error {
		redirect, _ := callbackURL(t, u)
		if s := get(t, redirect+"?state=forged&code=c"); s != http.StatusBadRequest {
			t.Errorf("forged callback: %d", s)
		}
		return b.open(u)
	}
	tok, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: open, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
	if err != nil || tok.Refresh == "" || iss.Local.CodeGrants.Load() != 1 {
		t.Errorf("Login after a forged callback: %v, code grants %d", err, iss.Local.CodeGrants.Load())
	}
}

// TestLogin_Callback: only one GET /callback with this login's state and a
// code is taken; one with this state but no code fails the login; other
// paths are 404.
func TestLogin_Callback(t *testing.T) {
	for _, tc := range []struct{ name, query, want string }{
		{"no code", "state={state}", "carries no code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			iss := testutil.NewIssuer(t)
			opened := make(chan string, 1)
			open := func(u string) error { opened <- u; return nil }
			errc := make(chan error, 1)
			go func() {
				_, err := testRealm(iss).Login(context.Background(), LoginOptions{Open: open, Out: &bytes.Buffer{}, Timeout: 10 * time.Second})
				errc <- err
			}()
			redirect, state := callbackURL(t, <-opened)
			base := strings.TrimSuffix(redirect, "/callback")
			if s := get(t, base+"/favicon.ico"); s != 404 {
				t.Errorf("other path: %d", s)
			}
			if s := get(t, redirect+"?"+strings.ReplaceAll(tc.query, "{state}", state)); s != 400 {
				t.Errorf("callback: %d", s)
			}
			if err := <-errc; err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Login: %v, want %q", err, tc.want)
			}
			if iss.Local.CodeGrants.Load() != 0 {
				t.Error("a code was exchanged")
			}
		})
	}
}

// TestLogin_SecondCallback: the callback is taken once.
func TestLogin_SecondCallback(t *testing.T) {
	cb := &callback{state: "s", result: make(chan callbackResult, 1)}
	srv := newCallbackServer(t, cb)
	if s := get(t, srv+"/callback?state=s&code=c"); s != 200 {
		t.Errorf("first: %d", s)
	}
	if s := get(t, srv+"/callback?state=s&code=c"); s != 404 {
		t.Errorf("second: %d", s)
	}
	if code, err := cb.wait(context.Background(), time.Second); code != "c" || err != nil {
		t.Errorf("wait = %q, %v", code, err)
	}
}

// TestCallback_PageBeforeResult: the whole page reaches the browser before
// the result is handed over, because Login closes the listener as soon as it
// has the result (F41/F23: a Shutdown waited on idle browser connections).
// The result channel is unbuffered, and the test takes the result only after
// it has read the page: a handler that sends first, or does not flush, never
// gets the page out and the request times out.
func TestCallback_PageBeforeResult(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		status      int
		page        string
	}{
		{"signed in", "state=s&code=c", 200, "emma-mcp: signed in. You can close this tab.\n"},
		{"refused", "state=s&error=access_denied&error_description=no", 400, "emma-mcp: sign-in failed: the sign-in was refused: access_denied: no\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cb := &callback{state: "s", result: make(chan callbackResult)}
			srv := newCallbackServer(t, cb)
			taken := false
			t.Cleanup(func() { // before the server closes: free a handler stuck on the send
				if !taken {
					select {
					case <-cb.result:
					case <-time.After(5 * time.Second):
					}
				}
			})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv+"/callback?"+tc.query, nil)
			resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				t.Fatalf("no page before the result was taken: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("reading the page: %v", err)
			}
			if resp.StatusCode != tc.status || string(body) != tc.page || resp.ContentLength != int64(len(tc.page)) {
				t.Errorf("status %d, page %q, Content-Length %d; want %d, %q, %d", resp.StatusCode, body, resp.ContentLength, tc.status, tc.page, len(tc.page))
			}
			select {
			case <-cb.result:
				taken = true
			case <-time.After(5 * time.Second):
				t.Fatal("no result")
			}
		})
	}
}

// TestLogin_NoBrowser: without a browser, or when it does not open, the
// URL is printed and the login times out with nothing stored (AC3).
func TestLogin_NoBrowser(t *testing.T) {
	iss := testutil.NewIssuer(t)
	var out bytes.Buffer
	_, err := testRealm(iss).Login(context.Background(), LoginOptions{
		Open: func(string) error { return errors.New("no display") }, Out: &out, Timeout: 50 * time.Millisecond})
	if err == nil || err.Error() != "no sign-in within 50ms: nothing was stored (signed in on the portal and nothing came back here? that portal may not pass mcp_next on yet)" {
		t.Errorf("timeout: %v", err)
	}
	if !strings.Contains(out.String(), "Could not open a browser (no display): open the URL above.") || !signInLine.MatchString(out.String()) {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	_, err = testRealm(iss).Login(context.Background(), LoginOptions{Out: &out, Timeout: 50 * time.Millisecond})
	if err == nil || strings.Contains(out.String(), "Could not open") || !signInLine.MatchString(out.String()) {
		t.Errorf("no browser: %v\n%s", err, out.String())
	}
}

// TestLogin_Cancelled: a cancelled context ends the wait; no timeout given
// is the default 5 minutes.
func TestLogin_Cancelled(t *testing.T) {
	iss := testutil.NewIssuer(t)
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	_, err := testRealm(iss).Login(ctx, LoginOptions{Open: func(string) error { cancel(); return nil }, Out: &out})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Login: %v", err)
	}
	if !strings.Contains(out.String(), "up to 5m0s") {
		t.Errorf("output:\n%s", out.String())
	}
}
