// Package testutil is a fake of the emma customer gateway for tests: the
// token routes and GET /v1/projects, which is what the SDK needs to resolve
// a service app's scope, and the /v2 routes installed with [Gateway.On]:
// [Gateway.Catalog] installs the catalogue and lookup routes and
// [Gateway.State] the plan, preset, instance and order reads and
// [Gateway.Writes] the plan check and the writes, answered with fixtures
// recorded on dev (catalog.go, state.go, write.go, testdata/).
package testutil

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// Credentials the fake gateway accepts.
const (
	ClientID     = "test-client"
	ClientSecret = "test-secret" //nolint:gosec // a fake credential of the fake gateway
)

// Gateway is a fake customer gateway on an httptest server.
type Gateway struct {
	Company, Group, Project uuid.UUID
	// Permission is the permissionLevel claim of the tokens it issues.
	Permission string
	// IssueStatus, when not 0, is the status every issue-token call answers.
	IssueStatus atomic.Int32
	// Issues counts the issue-token calls.
	Issues atomic.Int32
	// ProjectReads counts the GET /v1/projects calls (any page).
	ProjectReads atomic.Int32
	// Accept, when set, also admits the bearer tokens it accepts (a signed-in
	// user's platform token, in remote mode).
	Accept func(token string) bool

	srv *httptest.Server

	mu       sync.Mutex
	routes   map[string]http.HandlerFunc
	requests []Request
	bearers  []string
}

// Bearers returns the bearer token of every request the gateway saw, in
// order, one entry per request that carried one.
func (g *Gateway) Bearers() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.bearers...)
}

// authorized reports whether r carries a token the gateway admits: a
// Bearer token and no DPoP proof (API calls send none, in local mode too).
func (g *Gateway) authorized(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && r.Header.Get("DPoP") == "" && (tok == g.token() || (g.Accept != nil && g.Accept(tok)))
}

// NewGateway starts a fake gateway, closed when the test ends.
func NewGateway(t *testing.T) *Gateway {
	t.Helper()
	g := &Gateway{Company: uuid.New(), Group: uuid.New(), Project: uuid.New(), Permission: "MANAGE",
		routes: map[string]http.HandlerFunc{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

// BaseURL is the API base URL, with its /external prefix.
func (g *Gateway) BaseURL() string { return g.srv.URL + "/external" }

// Client is an HTTP client of the fake gateway.
func (g *Gateway) Client() *http.Client { return g.srv.Client() }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		g.mu.Lock()
		g.bearers = append(g.bearers, tok)
		g.mu.Unlock()
	}
	if r.Method == http.MethodGet && r.URL.Path == "/external/v1/projects" {
		g.ProjectReads.Add(1)
	}
	if g.route(w, r) {
		return
	}
	switch r.URL.Path {
	case "/external/v1/issue-token":
		g.Issues.Add(1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["clientId"] != ClientID || body["clientSecret"] != ClientSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED", "message": "bad credentials"})
			return
		}
		if s := g.IssueStatus.Load(); s != 0 {
			writeJSON(w, int(s), map[string]any{"code": "UNAVAILABLE", "message": "issue refused"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"accessToken": g.token(), "refreshToken": "r", "expiresIn": 300, "refreshExpiresIn": 1800,
		})
	case "/external/v1/projects":
		if !g.authorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"last": true, "content": []map[string]any{
			{"id": 1, "name": "other", "globalId": uuid.NewString(), "projectGroupId": uuid.NewString()},
			{"id": 2, "name": "app", "globalId": g.Project.String(), "projectGroupId": g.Group.String()},
		}})
	default:
		http.NotFound(w, r)
	}
}

// token is the unsigned JWT the fake issues: the SDK reads its claims
// without verifying them.
func (g *Gateway) token() string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{
		"companyGlobalId": g.Company.String(), "projectGlobalId": g.Project.String(),
		"permissionLevel": g.Permission, "projectId": 1597,
	})
	return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc(payload) + ".sig"
}
