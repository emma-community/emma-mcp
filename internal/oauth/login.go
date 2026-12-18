package oauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
)

// DefaultLoginTimeout is how long a login waits for the browser.
const DefaultLoginTimeout = 5 * time.Minute

// LoginOptions are how a login reaches the user.
type LoginOptions struct {
	// Open opens the sign-in URL in a browser; nil only prints it. When it
	// fails, the URL is still printed and the login keeps waiting.
	Open func(url string) error
	// Out gets the URL and the notes of the login (stderr).
	Out io.Writer
	// Timeout bounds the wait for the browser; 0 is [DefaultLoginTimeout].
	Timeout time.Duration
}

// Login signs the user in with the authorization code flow and PKCE S256:
// it listens on a loopback port, sends the user to the portal's sign-in page
// carrying the authorization request of the realm (the portal signs the user
// in, whichever way, and passes on to the request), takes the one callback
// whose state matches, and exchanges its code. The listener is closed when
// Login returns, whatever the outcome.
func (r Realm) Login(ctx context.Context, o LoginOptions) (Tokens, error) {
	if o.Timeout == 0 {
		o.Timeout = DefaultLoginTimeout
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return Tokens{}, fmt.Errorf("listening for the sign-in callback: %w", err)
	}
	addr := ln.Addr().String()
	cb := &callback{state: randomState(), result: make(chan callbackResult, 1)}
	cfg := r.config(fmt.Sprintf("http://%s/callback", addr))
	verifier := oauth2.GenerateVerifier()
	srv := &http.Server{Handler: loopbackHandler(addr, cb), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	// Close, not Shutdown: the callback page is on the wire before its
	// result is handed over, and a browser's idle preconnect would hold a
	// Shutdown for seconds.
	defer func() { _ = srv.Close() }()

	r.prompt(o, r.signInURL(cfg.AuthCodeURL(cb.state, oauth2.S256ChallengeOption(verifier))))

	code, err := cb.wait(ctx, o.Timeout)
	if err != nil {
		return Tokens{}, err
	}
	t, err := cfg.Exchange(r.context(ctx), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Tokens{}, fmt.Errorf("signing in: %w", r.tokenError(err))
	}
	return fromToken(t), nil
}

// signInURL is the portal's sign-in page of this contour, which takes the
// user to authURL (the realm's authorization request) once signed in.
func (r Realm) signInURL(authURL string) string {
	return r.Contour.PortalURL + "/auth/signin?" + url.Values{"mcp_next": {authURL}}.Encode()
}

// prompt prints the sign-in URL and opens it when it can.
func (r Realm) prompt(o LoginOptions, signInURL string) {
	_, _ = fmt.Fprintf(o.Out, "To sign in to emma (%s), open this URL in a browser:\n\n  %s\n\n"+
		"If the sign-in ends in an error, the client %s may not be set up on %s.\n", r.Contour.Name, signInURL, ClientID, r.Contour.Issuer)
	if o.Open != nil {
		if err := o.Open(signInURL); err != nil {
			_, _ = fmt.Fprintf(o.Out, "Could not open a browser (%v): open the URL above.\n", err)
		}
	}
	_, _ = fmt.Fprintf(o.Out, "Waiting for the sign-in (up to %s)...\n", o.Timeout)
}

// randomState is a 128-bit state of one login.
func randomState() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// loopbackHandler is the loopback server of one login: the callback at
// GET /callback, 404 for anything else, HEAD included (a pre-fetch must not
// use up the one-use callback). A request whose Host is not host
// (127.0.0.1:port) is 400: a page of another site cannot reach the server
// through a DNS name it controls (rebinding).
func loopbackHandler(host string, cb http.Handler) http.Handler {
	mux := http.NewServeMux()
	// No method in the pattern: a "GET /callback" pattern matches HEAD too.
	mux.Handle("/callback", cb)
	mux.HandleFunc("/", http.NotFound)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Host != host:
			http.Error(w, "emma-mcp: this server answers on "+host+" only", http.StatusBadRequest)
		case req.Method != http.MethodGet:
			http.NotFound(w, req)
		default:
			mux.ServeHTTP(w, req)
		}
	})
}

// callback serves the redirect of one login (GET /callback) with the
// login's state, once. A callback with another state is 400 and the login
// keeps waiting; a second one is 404.
type callback struct {
	state  string
	used   atomic.Bool
	result chan callbackResult
}

type callbackResult struct {
	code string
	err  error
}

func (c *callback) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	if q.Get("state") != c.state {
		http.Error(w, "emma-mcp: this answer does not belong to the sign-in in progress (state mismatch)", http.StatusBadRequest)
		return
	}
	if !c.used.CompareAndSwap(false, true) {
		http.NotFound(w, req)
		return
	}
	var res callbackResult
	switch {
	case q.Get("error") != "":
		res.err = fmt.Errorf("the sign-in was refused: %s: %s", q.Get("error"), q.Get("error_description"))
	case q.Get("code") == "":
		res.err = errors.New("the sign-in answer carries no code")
	default:
		res.code = q.Get("code")
	}
	status, page := http.StatusOK, "emma-mcp: signed in. You can close this tab.\n"
	if res.err != nil {
		status, page = http.StatusBadRequest, fmt.Sprintf("emma-mcp: sign-in failed: %v\n", res.err)
	}
	// The whole page goes out before the result: Login closes the listener
	// as soon as it has the result.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(page)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page)
	_ = http.NewResponseController(w).Flush()
	c.result <- res
}

// wait returns the code of the callback, or why there is none.
func (c *callback) wait(ctx context.Context, timeout time.Duration) (string, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-c.result:
		return res.code, res.err
	case <-timer.C:
		return "", fmt.Errorf("no sign-in within %s: nothing was stored (signed in on the portal and nothing came back here? that portal may not pass mcp_next on yet)", timeout)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
