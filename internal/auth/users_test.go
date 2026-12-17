package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// tokenEndpoint answers every exchange with h and counts the calls.
func tokenEndpoint(t *testing.T, h http.HandlerFunc) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// numbered answers the n-th exchange with the platform token "p<n>".
func numbered(life int) http.HandlerFunc {
	var n atomic.Int32
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"p%d","expires_in":%d}`, n.Add(1), life)
	}
}

func TestExchanger_Cache(t *testing.T) {
	u, calls := tokenEndpoint(t, numbered(300))
	x := NewExchanger(u, "c", "s", nil)
	now := time.Unix(1_000_000, 0)
	x.now = func() time.Time { return now }
	ctx := t.Context()
	a, _ := x.Token(ctx, "user-a")
	a2, _ := x.Token(ctx, "user-a")
	b, _ := x.Token(ctx, "user-b")
	if a != "p1" || a2 != "p1" || b != "p2" || calls.Load() != 2 {
		t.Errorf("tokens %s %s %s after %d calls", a, a2, b, calls.Load())
	}
	for k := range x.cache {
		if strings.Contains(string(k[:]), "user-a") {
			t.Error("the cache key holds the token")
		}
	}
	// Shortly before expiry: exchanged again.
	now = now.Add(280 * time.Second)
	if a, _ = x.Token(ctx, "user-a"); a != "p3" {
		t.Errorf("near expiry: %s", a)
	}
	// Invalidate drops only the current token.
	x.Invalidate("user-a", "p1")
	if a, _ = x.Token(ctx, "user-a"); a != "p3" {
		t.Errorf("a stale invalidate dropped the token: %s", a)
	}
	x.Source("user-a").Invalidate("p3")
	if a, _ = x.Source("user-a").Token(ctx); a != "p4" {
		t.Errorf("after invalidate: %s", a)
	}
}

func TestExchanger_Bounded(t *testing.T) {
	u, _ := tokenEndpoint(t, numbered(300))
	x := NewExchanger(u, "c", "s", http.DefaultClient)
	x.max = 2
	now := time.Unix(1_000_000, 0)
	x.now = func() time.Time { return now }
	_, _ = x.Token(t.Context(), "a")
	now = now.Add(time.Second)
	_, _ = x.Token(t.Context(), "b")
	now = now.Add(time.Second)
	_, _ = x.Token(t.Context(), "c") // evicts a, which expires first
	if len(x.cache) != 2 {
		t.Fatalf("%d entries", len(x.cache))
	}
	if tok, _ := x.Token(t.Context(), "b"); tok != "p2" {
		t.Errorf("b was evicted: %s", tok)
	}
	// Expired entries go first.
	now = now.Add(time.Hour)
	_, _ = x.Token(t.Context(), "d")
	if len(x.cache) != 1 {
		t.Errorf("%d entries after expiry", len(x.cache))
	}
}

func TestExchanger_Request(t *testing.T) {
	var form, id, secret string
	u, _ := tokenEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm.Encode()
		id, secret, _ = r.BasicAuth()
		_, _ = w.Write([]byte(`{"access_token":"p","expires_in":0}`))
	})
	x := NewExchanger(u, "emma-mcp-server", "s&cret", nil)
	if _, err := x.Token(t.Context(), "subject"); err != nil {
		t.Fatal(err)
	}
	want := "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Atoken-exchange" +
		"&requested_token_type=urn%3Aietf%3Aparams%3Aoauth%3Atoken-type%3Aaccess_token" +
		"&subject_token=subject&subject_token_type=urn%3Aietf%3Aparams%3Aoauth%3Atoken-type%3Aaccess_token"
	if form != want || id != "emma-mcp-server" || secret != "s%26cret" { //nolint:gosec // a fake secret, form-encoded as RFC 6749 2.3.1 wants
		t.Errorf("form %s, client %s/%s", form, id, secret)
	}
	// No expires_in: a minute.
	for _, e := range x.cache {
		if d := time.Until(e.expiry); d < 50*time.Second || d > time.Minute {
			t.Errorf("expiry in %v", d)
		}
	}
}

func TestExchanger_Errors(t *testing.T) {
	long := strings.Repeat("d", 300)
	for _, c := range []struct {
		name  string
		h     http.HandlerFunc
		class int
		want  string
	}{
		{"refused", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_token","error_description":"` + long + `"}`))
		}, errclass.Auth, "HTTP 400: invalid_token (" + strings.Repeat("d", 200) + "…)"},
		{"refused, no body", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}, errclass.Auth, "token exchange refused: HTTP 403"},
		{"unavailable", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}, errclass.Unknown, "HTTP 502"},
		{"no token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"token_type":"Bearer"}`))
		}, errclass.Auth, "no access_token"},
		{"cut short", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{`))
		}, errclass.Unknown, "reading the answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u, _ := tokenEndpoint(t, c.h)
			_, err := NewExchanger(u, "c", "s", nil).Token(t.Context(), "the-subject")
			if errclass.Of(err) != c.class || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "the-subject") {
				t.Errorf("error %v (class %d)", err, errclass.Of(err))
			}
		})
	}
	// No answer at all.
	_, err := NewExchanger("http://127.0.0.1:1/token", "c", "s", nil).Token(t.Context(), "the-subject")
	if errclass.Of(err) != errclass.Unknown || !errclass.NoWrite(err) {
		t.Errorf("unreachable: %v", err)
	}
	_, err = NewExchanger("://bad", "c", "s", nil).Token(t.Context(), "the-subject")
	if err == nil {
		t.Error("bad URL passed")
	}
}

func TestCaller_NoToken(t *testing.T) {
	c := NewCaller("secret-token", "sub-1", []string{"mcp:read"})
	for _, s := range []string{c.String(), fmt.Sprintf("%v %+v %#v %s", c, c, c, c)} {
		if strings.Contains(s, "secret-token") || !strings.Contains(s, "sub-1") {
			t.Errorf("printed %q", s)
		}
	}
	if _, ok := CallerFrom(context.Background()); ok {
		t.Error("a caller from nothing")
	}
}

// users is a Users source in front of the fake gateway with a token
// endpoint answering h.
func users(t *testing.T, g *testutil.Gateway, h http.HandlerFunc) *Users {
	t.Helper()
	u, _ := tokenEndpoint(t, h)
	return NewUsers(NewExchanger(u, "c", "s", nil), config.Settings{APIURL: g.BaseURL(), ClientID: "ignored"}, g.Client())
}

// platform answers every exchange with an unsigned platform token of claims.
func platform(claims map[string]any) (string, http.HandlerFunc) {
	tok := testutil.Unsigned(claims)
	return tok, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":300}`, tok)
	}
}

func TestUsers(t *testing.T) {
	g := testutil.NewGateway(t)
	tok, h := platform(map[string]any{"companyGlobalId": g.Company.String(), "uid": "7", "email": "e@x"})
	g.Accept = func(s string) bool { return s == tok }
	u := users(t, g, h)
	ctx := WithCaller(t.Context(), NewCaller("user-token", "sub", []string{"mcp:read"}))

	who, err := u.User(ctx)
	if err != nil || who.CompanyID != g.Company.String() || who.UserID != "7" || who.Email != "e@x" || who.Scopes[0] != "mcp:read" {
		t.Errorf("user %+v %v", who, err)
	}
	ps, err := u.Projects(ctx)
	if err != nil || len(ps) != 2 {
		t.Errorf("projects %v %v", ps, err)
	}
	c, err := u.Client(WithProject(ctx, g.Project.String()))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := c.Scope(ctx)
	if s.CompanyID != g.Company || s.ProjectGroupID != g.Group || s.ProjectID != g.Project {
		t.Errorf("scope %+v", s)
	}
	// Without a project: a client with no scope.
	c, err = u.Client(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Scope(ctx); err == nil {
		t.Error("an unscoped client has a scope")
	}
	// Unknown and malformed projects.
	_, err = u.Client(WithProject(ctx, uuid.NewString()))
	if e := toolerr.Of(err); e.Code != toolerr.CodeNotFound || !strings.Contains(e.Hint, "emma_projects_list") {
		t.Errorf("unknown project %+v", e)
	}
	_, err = u.Client(WithProject(ctx, uuid.Nil.String()))
	if e := toolerr.Of(err); e.Code != toolerr.CodeUsage {
		t.Errorf("nil project %+v", e)
	}
}

func TestUsers_Errors(t *testing.T) {
	g := testutil.NewGateway(t)
	noCaller := t.Context()
	u := users(t, g, numbered(300))
	if _, err := u.Client(noCaller); errclass.Of(err) != errclass.Auth {
		t.Errorf("client without a caller: %v", err)
	}
	if _, err := u.Projects(noCaller); errclass.Of(err) != errclass.Auth {
		t.Errorf("projects without a caller: %v", err)
	}
	if _, err := u.User(noCaller); errclass.Of(err) != errclass.Auth {
		t.Errorf("user without a caller: %v", err)
	}
	ctx := WithCaller(t.Context(), NewCaller("user-token", "sub", nil))
	project := WithProject(ctx, g.Project.String())
	// The platform token is not a JWT ("p1").
	if _, err := u.User(ctx); errclass.Of(err) != errclass.Auth || !strings.Contains(err.Error(), "not a JWT") {
		t.Errorf("user: %v", err)
	}
	if _, err := u.Client(project); errclass.Of(err) != errclass.Auth {
		t.Errorf("client: %v", err)
	}
	// Claims that do not decode; no company.
	_, bad := platform(nil)
	for _, h := range []http.HandlerFunc{
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"access_token":"a.!!.c","expires_in":300}`))
		},
		bad,
	} {
		u := users(t, g, h)
		if _, err := u.Client(project); errclass.Of(err) != errclass.Auth {
			t.Errorf("client: %v", err)
		}
	}
	// The exchange fails.
	refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }
	u = users(t, g, refuse)
	if _, err := u.Client(project); errclass.Of(err) != errclass.Auth {
		t.Errorf("client, exchange refused: %v", err)
	}
	// The gateway refuses the platform token: the projects lookup fails.
	_, h := platform(map[string]any{"companyGlobalId": g.Company.String()})
	u = users(t, g, h)
	if _, err := u.Client(project); errclass.Of(err) != errclass.Auth {
		t.Errorf("client, token refused: %v", err)
	}
	// Settings the SDK refuses.
	u = NewUsers(NewExchanger("http://x", "c", "s", nil), config.Settings{Contour: "qa"}, nil)
	if _, err := u.Client(ctx); errclass.Of(err) != errclass.Usage {
		t.Errorf("bad contour: %v", err)
	}
	if _, err := u.Projects(ctx); errclass.Of(err) != errclass.Usage {
		t.Errorf("bad contour, projects: %v", err)
	}
	if !errors.As(errNoCaller, new(*errclass.AuthError)) {
		t.Error("errNoCaller is not an auth error")
	}
}
