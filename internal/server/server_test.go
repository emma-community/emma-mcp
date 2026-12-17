package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// connect serves srv over in-memory transports and returns a client session.
func connect(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := t.Context()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// serviceApp is the source of the fake gateway's app with the given secret.
func serviceApp(g *testutil.Gateway, secret string) auth.Source {
	return auth.NewServiceApp(config.Settings{
		APIURL: g.BaseURL(), ClientID: testutil.ClientID, ClientSecret: secret,
	}, g.Client())
}

func listTools(t *testing.T, cs *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.Tools
}

func callWhoami(t *testing.T, cs *mcp.ClientSession) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_whoami"})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// conforms checks a result's structuredContent against the outputSchema the
// server lists for the tool, as a validating client (the TypeScript SDK)
// does, error results included.
func conforms(t *testing.T, cs *mcp.ClientSession, tool string, res *mcp.CallToolResult) {
	t.Helper()
	var schema *jsonschema.Schema
	for _, tl := range listTools(t, cs) {
		if tl.Name == tool {
			decode(t, tl.OutputSchema, &schema)
		}
	}
	if schema == nil {
		t.Fatalf("no tool %s", tool)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var instance any
	decode(t, res.StructuredContent, &instance)
	if err := resolved.Validate(instance); err != nil {
		t.Errorf("structuredContent does not match the outputSchema: %v", err)
	}
}

// decode re-reads a structuredContent value into v.
func decode(t *testing.T, sc any, v any) {
	t.Helper()
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("structuredContent %s: %v", b, err)
	}
}

func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("content has %d blocks, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}

func TestListTools_Whoami(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{}))
	// The SDK's client speaks the pinned revision, through server/discover.
	if ir := cs.InitializeResult(); ir == nil || ir.ProtocolVersion != "2026-07-28" || ir.ServerInfo == nil || ir.ServerInfo.Name != Name {
		t.Errorf("discovery %+v", ir)
	}
	var tool *mcp.Tool
	for _, tl := range listTools(t, cs) {
		if tl.Name == "emma_whoami" {
			tool = tl
		}
	}
	if tool == nil {
		t.Fatal("no emma_whoami")
	}
	if a := tool.Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("annotations %+v, want readOnlyHint", a)
	}
	b, err := json.Marshal(tool.OutputSchema)
	if err != nil {
		t.Fatal(err)
	}
	type object struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	var schema struct {
		Type  string   `json:"type"`
		AnyOf []object `json:"anyOf"`
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	// Either the identity or a tool error.
	if schema.Type != "object" || len(schema.AnyOf) != 2 {
		t.Fatalf("outputSchema %s", b)
	}
	for i, props := range [][]string{{"companyId", "projectGroupId", "projectId", "permissionLevel"}, {"code", "message", "hint"}} {
		branch := schema.AnyOf[i]
		for _, p := range props {
			if _, ok := branch.Properties[p]; !ok {
				t.Errorf("outputSchema branch %d lacks %s: %s", i, p, b)
			}
		}
		if branch.Type != "object" || len(branch.Required) != len(props) {
			t.Errorf("outputSchema branch %d: %+v", i, branch)
		}
	}
	if g.Issues.Load() != 0 {
		t.Error("listing the tools called the API")
	}
}

func TestWhoami(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{}))
	res := callWhoami(t, cs)
	if res.IsError {
		t.Fatalf("error result: %s", text(t, res))
	}
	conforms(t, cs, "emma_whoami", res)
	var id Identity
	decode(t, res.StructuredContent, &id)
	want := Identity{CompanyID: g.Company.String(), ProjectGroupID: g.Group.String(), ProjectID: g.Project.String(), PermissionLevel: "MANAGE"}
	if id != want {
		t.Errorf("identity %+v, want %+v", id, want)
	}
	line := text(t, res)
	if strings.Contains(line, "\n") || !strings.Contains(line, g.Project.String()) || !strings.Contains(line, "permission MANAGE") {
		t.Errorf("summary %q", line)
	}
	// The second call reuses the client: no new token.
	_ = callWhoami(t, cs)
	if n := g.Issues.Load(); n != 1 {
		t.Errorf("%d token issues, want 1", n)
	}
}

// toolError reads the structured error of an isError result.
func toolError(t *testing.T, res *mcp.CallToolResult) toolerr.Error {
	t.Helper()
	if !res.IsError {
		t.Fatalf("not an error: %+v", res.StructuredContent)
	}
	var e toolerr.Error
	decode(t, res.StructuredContent, &e)
	if !strings.HasPrefix(text(t, res), e.Code+": ") {
		t.Errorf("text %q does not start with the code %s", text(t, res), e.Code)
	}
	return e
}

func TestWhoami_AuthError(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, "wrong-secret"), Options{}))
	res := callWhoami(t, cs)
	conforms(t, cs, "emma_whoami", res)
	e := toolError(t, res)
	if e.Code != toolerr.CodeAuth || e.Details["status"] != float64(http.StatusUnauthorized) || e.Details["reason"] != "UNAUTHORIZED" {
		t.Errorf("error %+v", e)
	}
	if !strings.Contains(e.Hint, "do not retry") {
		t.Errorf("hint %q", e.Hint)
	}
	for _, leak := range []string{"wrong-secret", testutil.ClientSecret} {
		if strings.Contains(e.Message, leak) {
			t.Errorf("message leaks a secret: %q", e.Message)
		}
	}
}

func TestWhoami_NoCredentials(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, ""), Options{}))
	e := toolError(t, callWhoami(t, cs))
	if e.Code != toolerr.CodeAuth || !strings.Contains(e.Message, "EMMA_CLIENT_SECRET") {
		t.Errorf("error %+v", e)
	}
	if g.Issues.Load() != 0 {
		t.Error("no credentials, yet a token was asked for")
	}
}

// TestWhoami_TokenUnavailable: a 503 from the token route is no verdict on
// the credentials: UNKNOWN, nothing written, safe to call again.
func TestWhoami_TokenUnavailable(t *testing.T) {
	g := testutil.NewGateway(t)
	g.IssueStatus.Store(http.StatusServiceUnavailable)
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{}))
	e := toolError(t, callWhoami(t, cs))
	if e.Code != toolerr.CodeUnknown || e.Details["reason"] != "UNAVAILABLE" || e.Details["status"] != float64(503) || !strings.Contains(e.Hint, "safe") {
		t.Errorf("error %+v", e)
	}
}

// TestWhoami_BadBaseURL: settings the SDK refuses are a usage error.
func TestWhoami_BadBaseURL(t *testing.T) {
	src := auth.NewServiceApp(config.Settings{APIURL: "ftp://x", ClientID: "a", ClientSecret: "b"}, nil)
	cs := connect(t, New(src, Options{}))
	if e := toolError(t, callWhoami(t, cs)); e.Code != toolerr.CodeUsage {
		t.Errorf("error %+v", e)
	}
}

// fakeWrite is a write tool for the read-only tests, independent of the catalog.
func fakeWrite() entry {
	return typed(&mcp.Tool{Name: "emma_fake_delete", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)}},
		func(context.Context, *mcp.CallToolRequest, noInput) (*mcp.CallToolResult, Identity, error) {
			return nil, Identity{}, nil
		})
}

func TestVisible_ReadOnly(t *testing.T) {
	read := tools{}.whoami()
	bare := typed(&mcp.Tool{Name: "emma_unannotated"},
		func(context.Context, *mcp.CallToolRequest, noInput) (*mcp.CallToolResult, Identity, error) {
			return nil, Identity{}, nil
		})
	all := []entry{read, fakeWrite(), bare}
	names := func(es []entry) (out []string) {
		for _, e := range es {
			out = append(out, e.tool.Name)
		}
		return out
	}
	if got := names(visible(all, Options{})); strings.Join(got, ",") != "emma_whoami,emma_fake_delete,emma_unannotated" {
		t.Errorf("all: %v", got)
	}
	// A tool without annotations counts as a write.
	if got := names(visible(all, Options{ReadOnly: true})); strings.Join(got, ",") != "emma_whoami" {
		t.Errorf("read-only: %v", got)
	}
}

// TestNew_ReadOnly: the read-only server lists every read and no write.
func TestNew_ReadOnly(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{ReadOnly: true}))
	reads := 0
	for _, e := range catalog(nil) {
		if e.readOnly() {
			reads++
		}
	}
	if n, all := len(listTools(t, cs)), len(catalog(nil)); n != reads || n != 17 || all != 24 {
		t.Errorf("%d tools of %d, want the %d reads (17 of 24)", n, all, reads)
	}
}

// TestCatalog_Conventions: names follow emma_<object>_<verb>, every tool is
// annotated and described (README, Tools).
func TestCatalog_Conventions(t *testing.T) {
	name := regexp.MustCompile(`^emma_[a-z]+(_[a-z]+)*$`)
	seen := map[string]bool{}
	for _, e := range catalog(nil) {
		tool := e.tool
		if !name.MatchString(tool.Name) || seen[tool.Name] {
			t.Errorf("tool name %q", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Annotations == nil || tool.Description == "" || tool.Title == "" {
			t.Errorf("tool %s lacks annotations, a title or a description", tool.Name)
		}
	}
}

func TestTyped_PanicsOnANonObjectOutput(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "emma_bad") {
			t.Errorf("recovered %v", r)
		}
	}()
	typed(&mcp.Tool{Name: "emma_bad"}, func(context.Context, *mcp.CallToolRequest, noInput) (*mcp.CallToolResult, []string, error) {
		return nil, nil, nil
	})
}

// toolEntryBudget bounds each tool in tools/list, which an agent reads whole
// before its first call. The outputSchemas are shallow
// ([toolerr.Shallow]); a tool that outgrows the budget needs a decision, not
// a deeper cut. The largest entry today is emma_preset_create, about 4.0 KB.
const toolEntryBudget = 4 << 10

// TestListTools_Budget: every tool, as tools/list sends it (name,
// description, input and output schema, annotations), stays within
// toolEntryBudget. The budget is per tool so that adding tools does not
// trip it; an agent's cost grows with the tool count, not the schemas.
func TestListTools_Budget(t *testing.T) {
	g := testutil.NewGateway(t)
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{}))
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("tools/list: %d bytes, %d tools", len(b), len(res.Tools))
	for _, tl := range res.Tools {
		e, err := json.Marshal(tl)
		if err != nil {
			t.Fatal(err)
		}
		if len(e) > toolEntryBudget {
			t.Errorf("%s: tool entry is %d bytes, over %d", tl.Name, len(e), toolEntryBudget)
		}
	}
}
