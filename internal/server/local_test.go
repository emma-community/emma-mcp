package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// localDir is a LocalDirectory that counts its project reads.
type localDir struct {
	projects      []emma.Project
	user          auth.User
	userErr       error
	reads, cached atomic.Int32
}

func (d *localDir) Client(context.Context) (*emma.Client, error) { return nil, errors.New("no client") }
func (d *localDir) User(context.Context) (auth.User, error)      { return d.user, d.userErr }
func (d *localDir) Projects(context.Context) ([]emma.Project, error) {
	d.reads.Add(1)
	return d.projects, nil
}
func (d *localDir) CachedProjects(context.Context) ([]emma.Project, error) {
	d.cached.Add(1)
	return d.projects, nil
}

func toolJSON(t *testing.T, tool *mcp.Tool) string {
	t.Helper()
	b, err := json.Marshal(tool)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestNewLocal_Tools is AC5: local mode lists the tools of serve, the
// same schemas, with its own emma_whoami; --read-only hides the 7 write
// tools.
func TestNewLocal_Tools(t *testing.T) {
	for _, tc := range []struct {
		golden   string
		readOnly bool
	}{{"serve", false}, {"serve-readonly", true}} {
		want := golden(t, tc.golden)
		got := listTools(t, connect(t, NewLocal(&localDir{}, Options{ReadOnly: tc.readOnly})))
		if len(got) != len(want.Tools) {
			t.Fatalf("%s: %d tools, want %d", tc.golden, len(got), len(want.Tools))
		}
		for i, tool := range got {
			var w mcp.Tool
			if err := json.Unmarshal(want.Tools[i], &w); err != nil {
				t.Fatal(err)
			}
			if tool.Name != w.Name {
				t.Errorf("%s: tool %d is %s, want %s", tc.golden, i, tool.Name, w.Name)
				continue
			}
			if tool.Name == "emma_whoami" {
				if strings.Contains(toolJSON(t, tool), "mcp:") || strings.Contains(toolJSON(t, tool), "scopes") {
					t.Errorf("local emma_whoami speaks of MCP scopes: %s", toolJSON(t, tool))
				}
				continue
			}
			if toolJSON(t, tool) != compact(t, want.Tools[i]) {
				t.Errorf("%s: %s differs from serve's", tc.golden, tool.Name)
			}
		}
	}
	all := listTools(t, connect(t, NewLocal(&localDir{}, Options{})))
	ro := listTools(t, connect(t, NewLocal(&localDir{}, Options{ReadOnly: true})))
	listed := map[string]bool{}
	for _, tool := range ro {
		listed[tool.Name] = true
	}
	var hidden []string
	for _, tool := range all {
		if !listed[tool.Name] {
			hidden = append(hidden, tool.Name)
			if !IsWrite(tool.Name) {
				t.Errorf("--read-only hides the read tool %s", tool.Name)
			}
		}
	}
	if len(hidden) != 7 {
		t.Errorf("--read-only hides %v, want the 7 write tools", hidden)
	}
}

// TestNewLocal_Instructions is C14: the instructions speak of the sign-in
// on this machine and --read-only, not of MCP scopes.
func TestNewLocal_Instructions(t *testing.T) {
	got := connect(t, NewLocal(&localDir{}, Options{})).InitializeResult().Instructions
	if strings.Contains(got, "mcp:") || !strings.Contains(got, "emma-mcp login") || !strings.Contains(got, "--read-only") {
		t.Errorf("instructions:\n%s", got)
	}
	// Only the lines on the sign-in and on writes differ from serve's.
	mine, serve := strings.Split(got, "\n"), strings.Split(golden(t, "serve").Instructions, "\n")
	if len(mine) != len(serve) {
		t.Fatalf("%d lines, serve has %d", len(mine), len(serve))
	}
	var differ []int
	for i := range mine {
		if mine[i] != serve[i] {
			differ = append(differ, i)
		}
	}
	if len(differ) != 2 {
		t.Errorf("lines %v differ from serve's, want the sign-in and the writes lines", differ)
	}
}

// TestNewLocal_Whoami: who the server acts as, with mode user and no
// scopes (C14); a failed sign-in is the tool error.
func TestNewLocal_Whoami(t *testing.T) {
	d := &localDir{user: auth.User{CompanyID: "c-1", UserID: "42", Email: "u@example.com"}}
	cs := connect(t, NewLocal(d, Options{}))
	res := callWhoami(t, cs)
	conforms(t, cs, "emma_whoami", res)
	var id LocalIdentity
	decode(t, res.StructuredContent, &id)
	if id != (LocalIdentity{CompanyID: "c-1", UserID: "42", Email: "u@example.com", Mode: "user"}) {
		t.Errorf("identity %+v", id)
	}
	if got := text(t, res); got != "User u@example.com (42) · company c-1 · acting as you" {
		t.Errorf("text %q", got)
	}
	d.userErr = &errclass.AuthError{Err: errors.New("not signed in to X: run `emma-mcp login --contour prod`")}
	res = callWhoami(t, cs)
	conforms(t, cs, "emma_whoami", res)
	if e := toolError(t, res); e.Code != toolerr.CodeAuth || !strings.Contains(e.Message, "emma-mcp login") {
		t.Errorf("error %+v", e)
	}
}

// TestNewLocal_ProjectPages is L5: the first page of emma_projects_list
// reads the list again; a cursor page is served from the kept list.
func TestNewLocal_ProjectPages(t *testing.T) {
	d := &localDir{}
	for i := range 25 {
		d.projects = append(d.projects, emma.Project{ID: uuid.New(), ProjectGroupID: uuid.New(), Name: fmt.Sprint("p", i)})
	}
	cs := connect(t, NewLocal(d, Options{}))
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_projects_list", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	var page ProjectList
	decode(t, res.StructuredContent, &page)
	if len(page.Items) != 20 || page.NextCursor == "" || d.reads.Load() != 1 || d.cached.Load() != 0 {
		t.Fatalf("first page: %d items, cursor %q, reads %d, cached %d", len(page.Items), page.NextCursor, d.reads.Load(), d.cached.Load())
	}
	res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_projects_list", Arguments: map[string]any{"cursor": page.NextCursor}})
	if err != nil {
		t.Fatal(err)
	}
	decode(t, res.StructuredContent, &page)
	if len(page.Items) != 5 || d.reads.Load() != 1 || d.cached.Load() != 1 {
		t.Errorf("second page: %d items, reads %d, cached %d", len(page.Items), d.reads.Load(), d.cached.Load())
	}
}
