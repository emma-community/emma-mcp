package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// Remote mode: the server acts as the signed-in user of each
// call, across that user's projects. The tool handlers do not know it: the
// difference is in how the tools are registered and in what each call's
// context carries.
//
//   - Every tool marked [entry.scoped] gets a required project argument,
//     patched into its input schema at registration. A receiving middleware
//     moves the argument, and the caller the HTTP layer verified, into the
//     call's context ([auth.WithProject], [auth.WithCaller]); the
//     [auth.Directory] builds the client from both.
//   - emma_whoami says who the user is, from their token's claims, without
//     a project; emma_projects_list lists the projects.

// remoteInstructions are the server's instructions in remote mode.
const remoteInstructions = `Tools for the emma cloud platform's customer API (new architecture).
Every call acts as the signed-in emma user; emma_whoami says who. Tools that act in a project take a project argument:
call emma_projects_list first and pass one of its ids.
To order a product: emma_cheapest (or emma_compute_types) picks a place and a compute type,
emma_product_template turns them into a plan with its whole topology, and its needs say what is still to fill;
emma_plan_check prices it without saving, emma_plan_create saves it with its price and projectionToken,
and emma_plan_order orders it: that is PAID, so show the user the price and get their consent first.
To follow what exists: emma_instances_list and emma_instance_get (with the operations possible now),
emma_orders_list, emma_order_get, and emma_order_wait for an order that still runs (call it again while done is false).
` + remoteWriteScope + `
A failed call is an error result with structuredContent {code, message, hint, details}: follow the hint.`

// remoteWriteScope is the sentence of remoteInstructions about the write
// scope; a --read-only server says it has no write tools instead.
const remoteWriteScope = "Write tools need the mcp:write scope: without it a call is refused and the client asks the user to grant it."

// localInstructions are the server's instructions in local mode: stdio
// acting as the user signed in with `emma-mcp login`.
const localInstructions = `Tools for the emma cloud platform's customer API (new architecture).
Every call acts as the emma user signed in on this machine with emma-mcp login; emma_whoami says who. Tools that act in a project take a project argument:
call emma_projects_list first and pass one of its ids.
To order a product: emma_cheapest (or emma_compute_types) picks a place and a compute type,
emma_product_template turns them into a plan with its whole topology, and its needs say what is still to fill;
emma_plan_check prices it without saving, emma_plan_create saves it with its price and projectionToken,
and emma_plan_order orders it: that is PAID, so show the user the price and get their consent first.
To follow what exists: emma_instances_list and emma_instance_get (with the operations possible now),
emma_orders_list, emma_order_get, and emma_order_wait for an order that still runs (call it again while done is false).
Writes follow your platform role and --read-only: the write tools are listed unless the server runs with --read-only.
A failed call is an error result with structuredContent {code, message, hint, details}: follow the hint.`

// projectArg is the name of the project argument.
const projectArg = "project"

// NewRemote returns the MCP server of remote mode, whose tools act through
// dir as the caller of each call. opts.ReadOnly hides the write tools as in
// [New]. Every caller lists every other tool; a write tool runs only for a
// caller with the write scope (callContext), and the HTTP layer answers such
// a call with 403 insufficient_scope so the client can step up.
func NewRemote(dir auth.Directory, opts Options) *mcp.Server {
	instructions := remoteInstructions
	if opts.ReadOnly {
		instructions = strings.Replace(instructions, remoteWriteScope, "This server is read-only: it offers no write tools.", 1)
	}
	return newUserServer(dir, profile{instructions: instructions, whoami: tools.userWhoami,
		pages: projectPages{first: dir.Projects, later: dir.Projects}, scoped: true}, opts)
}

// LocalDirectory is the [auth.Directory] of local mode, which keeps the
// user's project list: the first page of emma_projects_list reads it
// again, its later pages are served from what was read.
type LocalDirectory interface {
	auth.Directory
	// CachedProjects returns the project list as kept, reading it when
	// none is kept.
	CachedProjects(ctx context.Context) ([]emma.Project, error)
}

// NewLocal returns the MCP server of local mode: `emma-mcp stdio` acting
// through dir as the user signed in with `emma-mcp login`. It has the
// tools of remote mode; what differs is the text that speaks of the
// sign-in, and that writes follow the user's platform role and
// opts.ReadOnly, not MCP scopes.
func NewLocal(dir LocalDirectory, opts Options) *mcp.Server {
	return newUserServer(dir, profile{instructions: localInstructions, whoami: tools.localWhoami,
		pages: projectPages{first: dir.Projects, later: dir.CachedProjects}}, opts)
}

// profile is what tells the servers acting as a user apart.
type profile struct {
	instructions string
	whoami       func(tools) entry
	pages        projectPages
	// scoped: the caller's MCP scopes gate the write tools (remote mode).
	// Local mode has none: its user is the one signed in on this machine.
	scoped bool
}

// newUserServer returns a server whose tools act through dir as the user
// of each call, across that user's projects.
func newUserServer(dir auth.Directory, p profile, opts Options) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Title: Title, Version: buildinfo.Version()},
		&mcp.ServerOptions{Instructions: p.instructions})
	t := tools{src: dir, dir: dir, wait: opts.wait}
	for _, e := range visible(t.userEntries(p), opts) {
		tool := *e.tool
		if e.inProject {
			in, err := e.input()
			if err != nil {
				panic(fmt.Sprintf("tool %s: %v", tool.Name, err))
			}
			tool.InputSchema = withProject(in)
		}
		e.add(s, &tool)
	}
	s.AddReceivingMiddleware(callContext(p.scoped))
	return s
}

// userEntries are the tools of a server acting as a user: whoami of the
// user, the projects list, then every other tool of [tools.entries].
func (t tools) userEntries(p profile) []entry {
	out := []entry{p.whoami(t), projectsList(p.pages)}
	for _, e := range t.entries() {
		if e.tool.Name != "emma_whoami" {
			out = append(out, e)
		}
	}
	return out
}

// withProject adds the required project argument to the input schema in.
func withProject(in *jsonschema.Schema) *jsonschema.Schema {
	if in.Properties == nil {
		in.Properties = map[string]*jsonschema.Schema{}
	}
	in.Properties[projectArg] = &jsonschema.Schema{Type: "string", Format: "uuid",
		Description: "the project's global UUID, from emma_projects_list; the call acts in it"}
	in.Required = append(in.Required, projectArg)
	return in
}

// callContext is the receiving middleware of a user server: a tools/call
// runs with the caller the HTTP layer verified and its project argument in
// its context. Tools that take no project never see one: their schema
// refuses it. When scoped, a write tool is refused to a caller without
// mcp:write, on the name the SDK decoded.
func callContext(scoped bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok {
				return next(ctx, method, req)
			}
			var caller *auth.Caller
			if ex := call.GetExtra(); ex != nil && ex.TokenInfo != nil {
				if c, ok := ex.TokenInfo.Extra[auth.ExtraCaller].(auth.Caller); ok {
					ctx = auth.WithCaller(ctx, c)
					caller = &c
				}
			}
			// The scope boundary: the name the SDK decoded, not the HTTP layer's
			// own parse of the body, which only makes clients step up.
			if scoped && call.Params != nil && IsWrite(call.Params.Name) && (caller == nil || !slices.Contains(caller.Scopes, auth.ScopeWrite)) {
				return toolerr.Result(toolerr.WithHint(&errclass.AuthError{Err: errNoWriteScope}, hintNoWriteScope)), nil
			}
			if call.Params != nil && len(call.Params.Arguments) > 0 {
				var args map[string]json.RawMessage
				var project string
				if json.Unmarshal(call.Params.Arguments, &args) == nil && json.Unmarshal(args[projectArg], &project) == nil {
					ctx = auth.WithProject(ctx, project)
				}
			}
			return next(ctx, method, req)
		}
	}
}

// errNoWriteScope refuses a write tool to a caller without mcp:write.
var errNoWriteScope = errors.New("this tool needs the mcp:write scope, which the user did not grant at sign-in")

// hintNoWriteScope is what the agent does about [errNoWriteScope].
const hintNoWriteScope = "ask the user to sign in again and grant write access (mcp:write); do not retry until then"

// IsWrite reports whether name is a write tool: one a caller without the
// write scope may not call.
func IsWrite(name string) bool { return writeToolNames()[name] }

// writeToolNames are the names of the write tools, built once.
var writeToolNames = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	for _, e := range (tools{}).entries() {
		if !e.readOnly() {
			out[e.tool.Name] = true
		}
	}
	return out
})

// --- emma_whoami (remote)

// UserIdentity is who the server acts as in remote mode: the signed-in
// user, as the platform sees them.
type UserIdentity struct {
	CompanyID string   `json:"companyId" jsonschema:"the company's global UUID"`
	UserID    string   `json:"userId" jsonschema:"the user's id on the platform (claim uid)"`
	Email     string   `json:"email" jsonschema:"the user's email"`
	Scopes    []string `json:"scopes" jsonschema:"what the user granted this client at sign-in: mcp:read, and mcp:write for the write tools"`
}

func (t tools) userWhoami() entry {
	return typed(&mcp.Tool{
		Name:  "emma_whoami",
		Title: "Who am I",
		Description: "Show the signed-in user the server acts as: company, user id, email, and the scopes granted at sign-in " +
			"(mcp:write is needed for the write tools). Call it first to check the sign-in works; emma_projects_list lists the projects.",
		Annotations: readAnnotations(),
	}, t.handleUserWhoami)
}

func (t tools) handleUserWhoami(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, UserIdentity, error) {
	u, err := t.dir.User(ctx)
	if err != nil {
		return toolerr.Result(err), UserIdentity{}, nil
	}
	id := UserIdentity{CompanyID: u.CompanyID, UserID: u.UserID, Email: u.Email, Scopes: u.Scopes}
	if id.Scopes == nil {
		id.Scopes = []string{}
	}
	return textResult("User %s (%s) · company %s · scopes %s", id.Email, id.UserID, id.CompanyID,
		strings.Join(id.Scopes, " ")), id, nil
}

// --- emma_whoami (local)

// LocalIdentity is who the server acts as in local mode: the user signed in
// on this machine, as the platform sees them.
type LocalIdentity struct {
	CompanyID string `json:"companyId" jsonschema:"the company's global UUID"`
	UserID    string `json:"userId" jsonschema:"the user's id on the platform (claim uid)"`
	Email     string `json:"email" jsonschema:"the user's email"`
	Mode      string `json:"mode" jsonschema:"user: every call acts as this user, with their platform role"`
}

func (t tools) localWhoami() entry {
	return typed(&mcp.Tool{
		Name:  "emma_whoami",
		Title: "Who am I",
		Description: "Show the user the server acts as, signed in on this machine with emma-mcp login: company, user id and email. " +
			"Call it first to check the sign-in works; emma_projects_list lists the projects.",
		Annotations: readAnnotations(),
	}, t.handleLocalWhoami)
}

func (t tools) handleLocalWhoami(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, LocalIdentity, error) {
	u, err := t.dir.User(ctx)
	if err != nil {
		return toolerr.Result(err), LocalIdentity{}, nil
	}
	id := LocalIdentity{CompanyID: u.CompanyID, UserID: u.UserID, Email: u.Email, Mode: "user"}
	return textResult("User %s (%s) · company %s · acting as you", id.Email, id.UserID, id.CompanyID), id, nil
}

// --- emma_projects_list

type projectsListInput struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"projects per page, 1–100 (default 20)"`
	Cursor string `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// Project is a project the user can reach.
type Project struct {
	ID             string `json:"id" jsonschema:"the project's global UUID: the project argument of the other tools"`
	ProjectGroupID string `json:"projectGroupId" jsonschema:"the project group's UUID"`
	Name           string `json:"name" jsonschema:"the project's name"`
	Description    string `json:"description,omitempty" jsonschema:"the project's description"`
	CreatedAt      string `json:"createdAt,omitempty" jsonschema:"when the project was created (RFC 3339)"`
}

// ProjectList is a page of projects.
type ProjectList struct {
	Items      []Project `json:"items" jsonschema:"the projects: id is the project argument of every tool that acts in a project"`
	NextCursor string    `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func projectsList(pages projectPages) entry {
	return typed(&mcp.Tool{
		Name:  "emma_projects_list",
		Title: "List projects",
		Description: "List the projects the signed-in user can reach, a page at a time. " +
			"A project's id is the project argument of every tool that acts in a project.",
		InputSchema: listInputSchema[projectsListInput](),
		Annotations: readAnnotations(),
	}, pages.handle)
}

// projectPages is where emma_projects_list reads the list: first for the
// first page (no cursor), later for the pages of a cursor.
type projectPages struct {
	first, later func(ctx context.Context) ([]emma.Project, error)
}

func (p projectPages) handle(ctx context.Context, _ *mcp.CallToolRequest, in projectsListInput) (*mcp.CallToolResult, ProjectList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), ProjectList{}, nil
	}
	read := p.first
	if in.Cursor != "" {
		read = p.later
	}
	all, err := read(ctx)
	if err != nil {
		return toolerr.Result(err), ProjectList{}, nil
	}
	from, to := min(pr.Page*pr.Size, len(all)), min((pr.Page+1)*pr.Size, len(all))
	out := ProjectList{Items: make([]Project, 0, to-from)}
	for _, p := range all[from:to] {
		row := Project{ID: p.ID.String(), ProjectGroupID: p.ProjectGroupID.String(), Name: p.Name, Description: p.Description}
		if !p.CreatedAt.IsZero() {
			row.CreatedAt = p.CreatedAt.UTC().Format(time.RFC3339)
		}
		out.Items = append(out.Items, row)
	}
	pages := (len(all) + pr.Size - 1) / pr.Size
	out.NextCursor = nextCursor(pr, nil, pages)
	return textResult("%d of %d projects", len(out.Items), len(all)), out, nil
}
