package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/discovery"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// stand is a remote server in front of the fake gateway, signed in through
// the fake issuer.
type stand struct {
	g        *testutil.Gateway
	iss      *testutil.Issuer
	base     string // http://host:port
	resource string // base + /mcp
	log      *syncWriter
}

func newStand(t *testing.T, readOnly bool) *stand {
	t.Helper()
	g := testutil.NewGateway(t)
	g.Catalog()
	g.State()
	g.Writes()
	iss := testutil.NewIssuer(t)
	iss.Company = g.Company
	g.Accept = iss.Exchanged
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	st := &stand{g: g, iss: iss, base: base, resource: base + "/mcp", log: &syncWriter{}}
	h, err := NewHandler(t.Context(), Config{
		ResourceURL: st.resource, IssuerURL: iss.URL(),
		ExchangeClientID: testutil.ExchangeClientID, ExchangeClientSecret: testutil.ExchangeClientSecret,
		API: config.Settings{APIURL: g.BaseURL()}, ReadOnly: readOnly, Version: testVersion,
		Logger: slog.New(slog.NewJSONHandler(st.log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = h
	srv.Start()
	t.Cleanup(srv.Close)
	return st
}

// testVersion is the server version of the stand, so that it serves a card.
const testVersion = "v1.2.3"

// syncWriter is a log buffer shared by the server's goroutines.
type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// token mints a user token for this server with scope.
func (st *stand) token(t *testing.T, scope string) string {
	t.Helper()
	return st.iss.Mint(t, testutil.UserToken{Audience: []string{st.resource, "emma-mcp-server"}, Scope: scope})
}

// bearer adds a bearer token to every request.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// connect opens an MCP session over Streamable HTTP with token.
func (st *stand) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: st.resource, HTTPClient: &http.Client{Transport: bearer{token}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tl := range res.Tools {
		out = append(out, tl.Name)
	}
	return out
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func decode(t *testing.T, v any, into any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(err)
	}
}

func toolError(t *testing.T, res *mcp.CallToolResult) toolerr.Error {
	t.Helper()
	if !res.IsError {
		t.Fatalf("not an error: %+v", res.StructuredContent)
	}
	var e toolerr.Error
	decode(t, res.StructuredContent, &e)
	return e
}

// projectScoped are the tools that take a project argument in remote mode.
var projectScoped = []string{
	"emma_product_get", "emma_product_template", "emma_compute_types", "emma_cheapest", "emma_provider_accounts",
	"emma_plans_list", "emma_plan_get", "emma_plan_check", "emma_plan_create", "emma_plan_order", "emma_plan_delete",
	"emma_preset_create", "emma_instances_list", "emma_instance_get", "emma_instance_action", "emma_instance_delete",
	"emma_orders_list", "emma_order_get", "emma_order_wait",
}

func TestServe_ListTools(t *testing.T) {
	st := newStand(t, false)
	read := toolNames(t, st.connect(t, st.token(t, "openid mcp:read")))
	full := toolNames(t, st.connect(t, st.token(t, "openid mcp:read mcp:write")))
	// Every caller lists every tool: a client steps up to mcp:write on the
	// 403 of a write call (TestServe_WriteScope), so it must see them.
	if len(read) != 25 || !slices.Equal(read, full) {
		t.Errorf("%d tools with mcp:read, %d with mcp:write (want the same 25)", len(read), len(full))
	}
	for _, w := range []string{"emma_plan_order", "emma_plan_create", "emma_instance_delete", "emma_preset_delete"} {
		if !slices.Contains(read, w) {
			t.Errorf("%s: not listed with mcp:read alone", w)
		}
	}
	if !slices.Contains(read, "emma_whoami") || !slices.Contains(read, "emma_projects_list") {
		t.Errorf("read tools %v", read)
	}
	// The project argument: required on every scoped tool, absent elsewhere.
	res, err := st.connect(t, st.token(t, "mcp:read mcp:write")).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		var s struct {
			Properties map[string]struct {
				Type   any    `json:"type"`
				Format string `json:"format"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		decode(t, tl.InputSchema, &s)
		p, has := s.Properties["project"]
		want := slices.Contains(projectScoped, tl.Name)
		if has != want || slices.Contains(s.Required, "project") != want || (has && (p.Type != "string" || p.Format != "uuid")) {
			t.Errorf("%s: project property %v (%+v), required %v; want %v", tl.Name, has, p, s.Required, want)
		}
	}
	if st.g.Issues.Load() != 0 || st.iss.Exchanges.Load() != 0 {
		t.Error("listing the tools called the platform")
	}
}

func TestServe_Reads(t *testing.T) {
	st := newStand(t, false)
	user := st.token(t, "openid mcp:read")
	cs := st.connect(t, user)
	project := st.g.Project.String()

	res := call(t, cs, "emma_whoami", nil)
	var id struct {
		CompanyID, UserID, Email string
		Scopes                   []string
	}
	decode(t, res.StructuredContent, &id)
	if res.IsError || id.CompanyID != st.g.Company.String() || id.UserID != testutil.UserUID || id.Email != testutil.UserEmail ||
		!slices.Equal(id.Scopes, []string{"openid", "mcp:read"}) {
		t.Errorf("whoami %+v", res.StructuredContent)
	}

	res = call(t, cs, "emma_projects_list", map[string]any{"limit": 1})
	var pl struct {
		Items []struct {
			ID, ProjectGroupID, Name string
		}
		NextCursor string
	}
	decode(t, res.StructuredContent, &pl)
	if res.IsError || len(pl.Items) != 1 || pl.Items[0].Name != "other" || pl.NextCursor == "" {
		t.Fatalf("projects page 1 %+v", res.StructuredContent)
	}
	res = call(t, cs, "emma_projects_list", map[string]any{"cursor": pl.NextCursor})
	pl.NextCursor = ""
	decode(t, res.StructuredContent, &pl)
	if res.IsError || len(pl.Items) != 1 || pl.Items[0].ID != project || pl.Items[0].ProjectGroupID != st.g.Group.String() || pl.NextCursor != "" {
		t.Errorf("projects page 2 %+v", res.StructuredContent)
	}
	if e := toolError(t, call(t, cs, "emma_projects_list", map[string]any{"cursor": "nope"})); e.Code != toolerr.CodeUsage {
		t.Errorf("bad cursor %+v", e)
	}

	// One read per tool family; outside a project, then in one.
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"emma_products_list", nil},
		{"emma_presets_list", nil},
		{"emma_provider_accounts", map[string]any{"project": project}},
		{"emma_plans_list", map[string]any{"project": project}},
		{"emma_plan_get", map[string]any{"project": project, "planId": testutil.PlanID}},
		{"emma_instances_list", map[string]any{"project": project}},
		{"emma_instance_get", map[string]any{"project": project, "instanceId": testutil.NetworkID}},
		{"emma_orders_list", map[string]any{"project": project}},
		{"emma_order_get", map[string]any{"project": project, "orderId": testutil.OrderID}},
	} {
		if res := call(t, cs, c.tool, c.args); res.IsError {
			t.Errorf("%s: %+v", c.tool, res.StructuredContent)
		}
	}
	// The gateway saw only the exchanged token, exchanged once.
	bearers := st.g.Bearers()
	if len(bearers) == 0 {
		t.Fatal("the gateway saw no request")
	}
	for _, b := range bearers {
		if b == user || !st.iss.Exchanged(b) {
			t.Fatalf("the gateway saw a token that is not an exchanged one")
		}
	}
	if n := st.iss.Exchanges.Load(); n != 1 {
		t.Errorf("%d exchanges, want 1 (cached)", n)
	}
	if strings.Contains(st.log.String(), user) || !strings.Contains(st.log.String(), `"path":"/mcp"`) {
		t.Errorf("log leaks the token or misses the requests: %s", st.log.String())
	}
}

func TestServe_Project(t *testing.T) {
	st := newStand(t, false)
	cs := st.connect(t, st.token(t, "mcp:read"))
	e := toolError(t, call(t, cs, "emma_plans_list", map[string]any{"project": "00000000-0000-4000-8000-00000000abcd"}))
	if e.Code != toolerr.CodeNotFound || !strings.Contains(e.Hint, "emma_projects_list") || e.Details["project"] == nil {
		t.Errorf("unknown project %+v", e)
	}
	e = toolError(t, call(t, cs, "emma_plans_list", map[string]any{"project": "not-a-uuid"}))
	if e.Code != toolerr.CodeUsage || !strings.Contains(e.Hint, "emma_projects_list") {
		t.Errorf("bad project %+v", e)
	}
	// A scoped tool without a project is refused by its schema.
	if res := call(t, cs, "emma_plans_list", nil); !res.IsError {
		t.Error("plans_list without a project passed")
	}
	// A tool outside a project refuses one.
	if res := call(t, cs, "emma_products_list", map[string]any{"project": st.g.Project.String()}); !res.IsError {
		t.Error("products_list took a project")
	}
}

func TestServe_ExchangeFailure(t *testing.T) {
	st := newStand(t, false)
	user := st.token(t, "mcp:read")
	cs := st.connect(t, user)
	st.iss.ExchangeStatus.Store(http.StatusBadRequest)
	for _, tool := range []string{"emma_whoami", "emma_projects_list"} {
		e := toolError(t, call(t, cs, tool, nil))
		if e.Code != toolerr.CodeAuth || !strings.Contains(e.Message, "token exchange refused: HTTP 400: invalid_request (exchange refused)") ||
			strings.Contains(e.Message, user) {
			t.Errorf("%s: %+v", tool, e)
		}
	}
	e := toolError(t, call(t, cs, "emma_plans_list", map[string]any{"project": st.g.Project.String()}))
	if e.Code != toolerr.CodeAuth {
		t.Errorf("plans_list %+v", e)
	}
	st.iss.ExchangeStatus.Store(http.StatusServiceUnavailable)
	e = toolError(t, call(t, cs, "emma_products_list", nil))
	if e.Code != toolerr.CodeUnknown || !strings.Contains(e.Hint, "safe") {
		t.Errorf("503: %+v", e)
	}
	if len(st.g.Bearers()) != 0 {
		t.Error("the gateway was called without a platform token")
	}
}

// TestServe_WriteScopeBypass sends, with mcp:read only, write calls that a
// parse other than the SDK's may misread (PR review, 2026-12-21): none may
// reach the platform, whatever the gate makes of them.
func TestServe_WriteScopeBypass(t *testing.T) {
	for name, body := range map[string]func(args, del string) string{
		// encoding/json matches keys without case and keeps the last; the SDK
		// matches exactly, so it runs emma_plan_delete.
		"key case": func(args, _ string) string {
			return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"emma_plan_delete","Name":"emma_whoami",` + args + `}}`
		},
		// The SDK decodes the first value and ignores what follows.
		"trailing data": func(_, del string) string { return del + "x" },
		// One element the gate cannot decode, next to a write call.
		"mixed batch": func(_, del string) string {
			return `[` + del + `,{"jsonrpc":"2.0","id":3,"method":"tools/call","params":[]}]`
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := newStand(t, false)
			args := `"arguments":{"project":"` + st.g.Project.String() + `","planId":"` + testutil.PlanID + `"}`
			del := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"emma_plan_delete",` + args + `}}`
			status, out := st.postBody(t, st.token(t, "mcp:read"), body(args, del))
			if n := len(st.g.Requests("DELETE", "{scope}/deployment-plans/"+testutil.PlanID)); n != 0 {
				t.Fatalf("%d deletes reached the platform (status %d): %s", n, status, out)
			}
			if status == http.StatusOK && !strings.Contains(out, "mcp:write") {
				t.Errorf("200 without the scope refusal: %s", out)
			}
		})
	}
}

// postBody is post that also returns the response body.
func (st *stand) postBody(t *testing.T, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, st.resource, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// answer is the status and the WWW-Authenticate header of a response.
type answer struct {
	StatusCode int
	challenge  string
}

// post sends one JSON-RPC message to the MCP endpoint with token ("" for
// none) and returns the answer.
func (st *stand) post(t *testing.T, token, body string) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, st.resource, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return answer{StatusCode: resp.StatusCode, challenge: resp.Header.Get("WWW-Authenticate")}
}

const listBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func TestServe_Unauthorized(t *testing.T) {
	st := newStand(t, false)
	meta := `resource_metadata="` + st.base + `/.well-known/oauth-protected-resource/mcp"`
	resp := st.post(t, "", listBody)
	if resp.StatusCode != http.StatusUnauthorized || resp.challenge != `Bearer `+meta+`, scope="mcp:read"` {
		t.Errorf("no token: %d %q", resp.StatusCode, resp.challenge)
	}
	for _, c := range []struct {
		name string
		tok  testutil.UserToken
	}{
		{"portal ui audience", testutil.UserToken{Audience: []string{"ui"}, Scope: "mcp:read"}},
		{"no audience", testutil.UserToken{Scope: "mcp:read"}},
		{"expired", testutil.UserToken{Audience: []string{st.resource}, Scope: "mcp:read", Expiry: time.Now().Add(-2 * time.Minute)}},
		{"not yet valid", testutil.UserToken{Audience: []string{st.resource}, Scope: "mcp:read", NotBefore: time.Now().Add(5 * time.Minute)}},
		{"bad signature", testutil.UserToken{Audience: []string{st.resource}, Scope: "mcp:read", ForeignKey: true}},
		{"wrong issuer", testutil.UserToken{Audience: []string{st.resource}, Scope: "mcp:read", Issuer: "https://elsewhere/realms/emma"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := st.post(t, st.iss.Mint(t, c.tok), listBody)
			want := `Bearer error="invalid_token", ` + meta + `, scope="mcp:read"`
			if resp.StatusCode != http.StatusUnauthorized || resp.challenge != want {
				t.Errorf("%d %q", resp.StatusCode, resp.challenge)
			}
		})
	}
	resp = st.post(t, "not.a.jwt", listBody)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("garbage token: %d", resp.StatusCode)
	}
	// Within the leeway, an expired token still passes.
	resp = st.post(t, st.iss.Mint(t, testutil.UserToken{Audience: []string{st.resource}, Scope: "mcp:read",
		Expiry: time.Now().Add(-5 * time.Second)}), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if resp.StatusCode == http.StatusUnauthorized {
		t.Error("a token 5 s past exp was refused")
	}
	// A token without mcp:read: 403.
	resp = st.post(t, st.token(t, "openid"), listBody)
	if resp.StatusCode != http.StatusForbidden || resp.challenge != `Bearer error="insufficient_scope", `+meta+`, scope="mcp:read"` {
		t.Errorf("no mcp:read: %d %q", resp.StatusCode, resp.challenge)
	}
	if !strings.Contains(st.log.String(), `"reason":"audience"`) {
		t.Errorf("the log does not say why: %s", st.log.String())
	}
}

func TestServe_WriteScope(t *testing.T) {
	st := newStand(t, false)
	meta := `resource_metadata="` + st.base + `/.well-known/oauth-protected-resource/mcp"`
	want := `Bearer error="insufficient_scope", scope="mcp:read mcp:write", ` + meta
	del := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"emma_plan_delete","arguments":{"project":"` +
		st.g.Project.String() + `","planId":"` + testutil.PlanID + `"}}}`
	for _, body := range []string{del, "[" + del + "]"} {
		resp := st.post(t, st.token(t, "mcp:read"), body)
		if resp.StatusCode != http.StatusForbidden || resp.challenge != want {
			t.Errorf("write without mcp:write: %d %q", resp.StatusCode, resp.challenge)
		}
	}
	// Reads pass the gate; a body it cannot decode is 400 (fail closed).
	for _, body := range []string{listBody, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"emma_whoami"}}`} {
		if resp := st.post(t, st.token(t, "mcp:read"), body); resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest {
			t.Errorf("%s: %d", body, resp.StatusCode)
		}
	}
	for _, body := range []string{"[", "{"} {
		if resp := st.post(t, st.token(t, "mcp:read"), body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, resp.StatusCode)
		}
	}
	// With mcp:write the write runs.
	cs := st.connect(t, st.token(t, "mcp:read mcp:write"))
	res := call(t, cs, "emma_plan_delete", map[string]any{"project": st.g.Project.String(), "planId": testutil.PlanID})
	if res.IsError {
		t.Errorf("plan_delete %+v", res.StructuredContent)
	}
	if n := len(st.g.Requests("DELETE", "{scope}/deployment-plans/"+testutil.PlanID)); n != 1 {
		t.Errorf("%d deletes", n)
	}
}

func TestServe_ReadOnly(t *testing.T) {
	st := newStand(t, true)
	if n := len(toolNames(t, st.connect(t, st.token(t, "mcp:read mcp:write")))); n != 18 {
		t.Errorf("read-only server lists %d tools to a writer, want 18", n)
	}
	// No step-up: the scope would not help.
	del := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"emma_plan_delete","arguments":{}}}`
	if resp := st.post(t, st.token(t, "mcp:read"), del); resp.StatusCode == http.StatusForbidden {
		t.Error("read-only server asked for mcp:write")
	}
}

func TestServe_MetadataAndHealth(t *testing.T) {
	st := newStand(t, false)
	want := `{"resource":"` + st.resource + `","authorization_servers":["` + st.iss.URL() +
		`"],"scopes_supported":["mcp:read","mcp:write"],"bearer_methods_supported":["header"],"resource_name":"emma"}` + "\n"
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		resp, err := http.Get(st.base + path) //nolint:noctx // a test
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(b) != want || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
	}
	resp, err := http.Get(st.base + "/healthz") //nolint:noctx // a test
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "ok\n" {
		t.Errorf("healthz %d %q", resp.StatusCode, b)
	}
}

func TestNewHandler_Errors(t *testing.T) {
	iss := testutil.NewIssuer(t)
	ok := Config{ResourceURL: "https://emma-mcp.example/mcp", IssuerURL: iss.URL(),
		ExchangeClientID: "c", ExchangeClientSecret: "s"}
	for _, c := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"relative resource", func(c *Config) { c.ResourceURL = "/mcp" }, "resource URL"},
		{"resource with query", func(c *Config) { c.ResourceURL = "https://x/mcp?a=1" }, "resource URL"},
		{"no issuer", func(c *Config) { c.IssuerURL = "" }, "no issuer"},
		{"no secret", func(c *Config) { c.ExchangeClientSecret = "" }, "token-exchange client"},
		{"card refuses plain http", func(c *Config) { c.ResourceURL, c.Version = "http://emma-mcp.example/mcp", testVersion }, "want https"},
		{"issuer mismatch", func(c *Config) { c.IssuerURL = iss.URL() + "/" }, "discovering the issuer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := ok
			c.edit(&cfg)
			if _, err := NewHandler(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
	// A resource URL without a path serves MCP at the root.
	cfg := ok
	cfg.ResourceURL = "https://emma-mcp.example"
	h, err := NewHandler(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(listBody)))
	if rec.Code != http.StatusUnauthorized ||
		rec.Header().Get("WWW-Authenticate") != `Bearer resource_metadata="https://emma-mcp.example/.well-known/oauth-protected-resource", scope="mcp:read"` {
		t.Errorf("root endpoint: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestServe_BodyTooLarge(t *testing.T) {
	st := newStand(t, false)
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"x":"` + strings.Repeat("a", maxBody) + `"}}`
	if resp := st.post(t, st.token(t, "mcp:read"), big); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestStatusWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &statusWriter{ResponseWriter: rec, status: http.StatusOK}
	if w.Unwrap() != rec {
		t.Error("Unwrap")
	}
	w.WriteHeader(http.StatusTeapot)
	w.Flush()
	if w.status != http.StatusTeapot || !rec.Flushed {
		t.Errorf("status %d, flushed %v", w.status, rec.Flushed)
	}
}

// send sends a request without a token and returns the answer and its body.
func send(t *testing.T, h http.Handler, method, url string, header map[string]string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, url, strings.NewReader(listBody))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.String()
}

func TestServe_ServerCard(t *testing.T) {
	st := newStand(t, false)
	docs, err := discovery.New(testVersion, st.resource)
	if err != nil {
		t.Fatal(err)
	}
	card := st.base + "/mcp/server-card"
	// do sends a request without a token; the answer's body is read and closed.
	type answer struct {
		StatusCode int
		Header     http.Header
	}
	do := func(method string, header map[string]string) (answer, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, card, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return answer{resp.StatusCode, resp.Header}, string(b)
	}

	// GET, no token: the card with CORS, cache and ETag headers.
	resp, body := do(http.MethodGet, nil)
	etag := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusOK || body != string(docs.CardJSON()) {
		t.Fatalf("GET %d %s", resp.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Content-Type": "application/mcp-server-card+json", "Access-Control-Allow-Origin": "*",
		"Access-Control-Expose-Headers": "ETag", "Cache-Control": "public, max-age=3600",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("GET %s = %q, want %q", k, got, want)
		}
	}
	if len(etag) != 34 || etag[0] != '"' || strings.HasPrefix(etag, "W/") {
		t.Errorf("ETag %q, want a strong one", etag)
	}

	// HEAD: the headers, no body.
	resp, body = do(http.MethodHead, nil)
	if resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("ETag") != etag ||
		resp.Header.Get("Content-Type") != cardType {
		t.Errorf("HEAD %d %q %v", resp.StatusCode, body, resp.Header)
	}

	// If-None-Match: 304 without a body when it matches, else the card.
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		resp, body = do(http.MethodGet, map[string]string{"If-None-Match": inm})
		if resp.StatusCode != http.StatusNotModified || body != "" || resp.Header.Get("ETag") != etag {
			t.Errorf("If-None-Match %s: %d %q", inm, resp.StatusCode, body)
		}
	}
	resp, body = do(http.MethodGet, map[string]string{"If-None-Match": `"other"`})
	if resp.StatusCode != http.StatusOK || body != string(docs.CardJSON()) {
		t.Errorf("non-matching If-None-Match: %d", resp.StatusCode)
	}

	// OPTIONS: a CORS preflight.
	resp, body = do(http.MethodOptions, map[string]string{"Origin": "https://elsewhere.example", "Access-Control-Request-Method": "GET"})
	if resp.StatusCode != http.StatusNoContent || body != "" {
		t.Errorf("OPTIONS %d %q", resp.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Methods": "GET, HEAD, OPTIONS",
		"Access-Control-Allow-Headers": "Content-Type, If-None-Match",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("OPTIONS %s = %q, want %q", k, got, want)
		}
	}

	// Other methods: 405 with Allow.
	resp, _ = do(http.MethodPost, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Errorf("POST %d Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}

	// The MCP endpoint still wants a token, and the card is no prefix.
	meta := `resource_metadata="` + st.base + `/.well-known/oauth-protected-resource/mcp"`
	if a := st.post(t, "", listBody); a.StatusCode != http.StatusUnauthorized || !strings.Contains(a.challenge, meta) {
		t.Errorf("POST /mcp without a token: %d %q", a.StatusCode, a.challenge)
	}
	for _, path := range []string{"/mcp/server-card/x", "/mcp/server-cardx"} {
		r, err := http.Get(st.base + path) //nolint:noctx // a test
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
}

func TestNewHandler_ServerCardPath(t *testing.T) {
	iss := testutil.NewIssuer(t)
	for _, c := range []struct{ resource, card, mcp string }{
		{"http://127.0.0.1/custom/path", "/custom/path/server-card", "/custom/path"},
		{"http://127.0.0.1/custom/", "/custom/server-card", "/custom/"},
		{"http://127.0.0.1", "/server-card", "/"},
	} {
		t.Run(c.resource, func(t *testing.T) {
			h, err := NewHandler(t.Context(), Config{ResourceURL: c.resource, IssuerURL: iss.URL(),
				ExchangeClientID: "c", ExchangeClientSecret: "s", Version: testVersion})
			if err != nil {
				t.Fatal(err)
			}
			docs, err := discovery.New(testVersion, c.resource)
			if err != nil {
				t.Fatal(err)
			}
			if rec, body := send(t, h, http.MethodGet, c.card, nil); rec.Code != http.StatusOK || body != string(docs.CardJSON()) {
				t.Errorf("GET %s: %d %s", c.card, rec.Code, body)
			}
			if rec, _ := send(t, h, http.MethodPost, c.mcp, nil); rec.Code != http.StatusUnauthorized ||
				!strings.Contains(rec.Header().Get("WWW-Authenticate"), "resource_metadata=") {
				t.Errorf("POST %s: %d", c.mcp, rec.Code)
			}
			if c.card != "/mcp/server-card" && c.mcp != "/" {
				if rec, _ := send(t, h, http.MethodGet, "/mcp/server-card", nil); rec.Code != http.StatusNotFound {
					t.Errorf("GET /mcp/server-card: %d", rec.Code)
				}
			}
		})
	}
}

func TestNewHandler_DevelBuildServesNoCard(t *testing.T) {
	iss := testutil.NewIssuer(t)
	log := &syncWriter{}
	h, err := NewHandler(t.Context(), Config{ResourceURL: "https://emma-mcp.example/mcp", IssuerURL: iss.URL(),
		ExchangeClientID: "c", ExchangeClientSecret: "s", Version: "(devel)",
		Logger: slog.New(slog.NewJSONHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := send(t, h, http.MethodGet, "/mcp/server-card", nil); rec.Code != http.StatusNotFound {
		t.Errorf("card of a devel build: %d", rec.Code)
	}
	if rec, body := send(t, h, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK || body != "ok\n" {
		t.Errorf("healthz %d %q", rec.Code, body)
	}
	if rec, _ := send(t, h, http.MethodPost, "/mcp", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST /mcp: %d", rec.Code)
	}
	if n := strings.Count(log.String(), "server card not served"); n != 1 {
		t.Errorf("logged %d times: %s", n, log.String())
	}
}
