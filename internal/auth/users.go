package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// Scopes a signed-in user grants an MCP client: ScopeRead for
// any tool, ScopeWrite also for the write tools.
const (
	ScopeRead  = "mcp:read"
	ScopeWrite = "mcp:write"
)

// Caller is the signed-in user of one remote-mode request: their verified
// access token, its subject and the scopes it grants. The token is kept
// unexported and never printed: [Caller.String] and the %v verbs show the
// subject and scopes only.
type Caller struct {
	token   string
	Subject string
	Scopes  []string
}

// NewCaller returns the caller of a verified access token.
func NewCaller(token, subject string, scopes []string) Caller {
	return Caller{token: token, Subject: subject, Scopes: scopes}
}

// String shows the caller without the token.
func (c Caller) String() string {
	return fmt.Sprintf("caller %s [%s]", c.Subject, strings.Join(c.Scopes, " "))
}

// GoString shows the caller without the token, for %#v.
func (c Caller) GoString() string { return c.String() }

// ExtraCaller is the key of the [Caller] in the Extra of the go-sdk's
// auth.TokenInfo that the remote token verifier builds; the server moves it
// into the context of each tool call ([WithCaller]).
const ExtraCaller = "emma-mcp/caller"

type callerKey struct{}

type projectKey struct{}

// WithCaller returns ctx carrying c.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the caller ctx carries.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// WithProject returns ctx carrying the project argument of a tool call, as
// the agent wrote it: [Users] parses and checks it.
func WithProject(ctx context.Context, project string) context.Context {
	return context.WithValue(ctx, projectKey{}, project)
}

// projectFrom returns the project argument ctx carries.
func projectFrom(ctx context.Context) (string, bool) {
	p, ok := ctx.Value(projectKey{}).(string)
	return p, ok
}

// Directory is a [Source] that acts as the signed-in user of each call
// across that user's projects (remote mode): besides a client, it says who
// the user is and lists their projects.
type Directory interface {
	Source
	// User says who the caller of ctx is, as the platform sees them.
	User(ctx context.Context) (User, error)
	// Projects lists the projects the caller of ctx can reach.
	Projects(ctx context.Context) ([]emma.Project, error)
}

// User is who a signed-in caller is: the claims of their platform token
// and the scopes they granted the MCP client.
type User struct {
	CompanyID string
	UserID    string
	Email     string
	Scopes    []string
}

// hintProjects is the hint of a project argument that names no project of
// the user's.
const hintProjects = "call emma_projects_list and pass one of its ids as project"

// Users is the [Directory] of remote mode. For every call it exchanges the
// caller's token for a platform token ([Exchanger], cached) and builds a
// client with it; when the call carries a project argument ([WithProject]),
// the client's scope is fixed to that project (emma.WithScope): the company
// from the platform token's companyGlobalId, the project group from the
// project's row in the user's project list. Without a project argument the
// client has no scope, which is all a tool outside a project needs.
type Users struct {
	exchange *Exchanger
	api      apiClients
}

// NewUsers returns the [Users] source whose platform tokens come from x and
// whose API is the one s names (APIURL or Contour; nothing else of s is
// read). hc, when not nil, carries every API request.
func NewUsers(x *Exchanger, s config.Settings, hc *http.Client) *Users {
	return &Users{exchange: x, api: apiClients{settings: config.Settings{APIURL: s.APIURL, Contour: s.Contour}, http: hc,
		client: "emma-mcp-server"}}
}

// errNoCaller is a call without a signed-in user: the HTTP layer let it
// through, which it must not.
var errNoCaller = &errclass.AuthError{Err: errors.New("no signed-in user on this call")}

// Client returns a client acting as the caller of ctx, in the project ctx
// carries when it carries one. An unknown or unreachable project is a
// NOT_FOUND tool error whose hint names emma_projects_list.
func (u *Users) Client(ctx context.Context) (*emma.Client, error) {
	caller, ok := CallerFrom(ctx)
	if !ok {
		return nil, errNoCaller
	}
	ts := u.exchange.Source(caller.token)
	raw, scoped := projectFrom(ctx)
	if !scoped {
		return u.api.plain(ctx, ts)
	}
	return u.api.inProject(ctx, ts, raw, func(ctx context.Context, _ claims, plain *emma.Client) ([]emma.Project, error) {
		return plain.Projects(ctx)
	})
}

// apiClients builds the SDK clients of one API for the tokens of one
// Keycloak client.
type apiClients struct {
	settings config.Settings
	http     *http.Client
	// client is the Keycloak client whose tokens the clients carry, for the
	// error of a token without its claims.
	client string
}

// projectLister lists the projects of the user whose claims are c, with
// plain, a client of the user without a scope.
type projectLister func(ctx context.Context, c claims, plain *emma.Client) ([]emma.Project, error)

// inProject returns a client acting with ts in project raw: the company
// from the token's companyGlobalId, the project group from the project's
// row in the user's project list. A project not in the list is a NOT_FOUND
// tool error whose hint names emma_projects_list.
func (a apiClients) inProject(ctx context.Context, ts emma.TokenSource, raw string, list projectLister) (*emma.Client, error) {
	project, err := uuid.Parse(raw)
	if err != nil || project == uuid.Nil {
		return nil, toolerr.WithHint(errclass.Usagef("project %q is not a project id (a UUID)", raw), hintProjects)
	}
	token, err := ts.Token(ctx)
	if err != nil {
		return nil, err
	}
	claims, err := platformClaims(token)
	if err != nil {
		return nil, err
	}
	company, err := uuid.Parse(claims.CompanyGlobalID)
	if err != nil {
		return nil, &errclass.AuthError{Err: fmt.Errorf("the platform token carries no companyGlobalId: the %s client lacks its claim mapper", a.client)}
	}
	plain, err := a.plain(ctx, ts)
	if err != nil {
		return nil, err
	}
	projects, err := list(ctx, claims, plain)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.ID == project {
			return a.plain(ctx, ts, emma.WithScope(emma.Scope{CompanyID: company, ProjectGroupID: p.ProjectGroupID, ProjectID: project}))
		}
	}
	return nil, toolerr.WithHint(&errclass.RefusedError{Code: toolerr.CodeNotFound,
		Msg:     fmt.Sprintf("project %s is not one of the projects you can reach", project),
		Details: map[string]any{"project": project.String()}}, hintProjects)
}

// plain builds a client of the configured API with ts and extra.
func (a apiClients) plain(ctx context.Context, ts emma.TokenSource, extra ...emma.Option) (*emma.Client, error) {
	opts := append([]emma.Option{emma.WithTokenSource(ts)}, apiOptions(a.settings, a.http)...)
	c, err := emma.New(ctx, append(opts, extra...)...)
	if err != nil {
		return nil, errclass.Usagef("%v", err)
	}
	return c, nil
}

// Projects lists the projects the caller of ctx can reach.
func (u *Users) Projects(ctx context.Context) ([]emma.Project, error) {
	caller, ok := CallerFrom(ctx)
	if !ok {
		return nil, errNoCaller
	}
	c, err := u.api.plain(ctx, u.exchange.Source(caller.token))
	if err != nil {
		return nil, err
	}
	return c.Projects(ctx)
}

// User says who the caller of ctx is: the claims of their platform token,
// which this exchanges (so a working answer proves the platform credential
// works), and the scopes of their own token.
func (u *Users) User(ctx context.Context) (User, error) {
	caller, ok := CallerFrom(ctx)
	if !ok {
		return User{}, errNoCaller
	}
	token, err := u.exchange.Token(ctx, caller.token)
	if err != nil {
		return User{}, err
	}
	claims, err := platformClaims(token)
	if err != nil {
		return User{}, err
	}
	return User{CompanyID: claims.CompanyGlobalID, UserID: claims.UID, Email: claims.Email, Scopes: caller.Scopes}, nil
}

// claims are the platform token claims the server reads.
type claims struct {
	CompanyGlobalID string `json:"companyGlobalId"`
	UID             string `json:"uid"`
	Email           string `json:"email"`
}

// platformClaims decodes the claims of a platform token WITHOUT verifying
// it, as the SDK does: it came from the issuer's token endpoint, and the
// gateway verifies it on every call.
func platformClaims(token string) (claims, error) {
	var c claims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, &errclass.AuthError{Err: errors.New("the platform token is not a JWT")}
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil || json.Unmarshal(payload, &c) != nil {
		return c, &errclass.AuthError{Err: errors.New("the platform token's claims do not decode")}
	}
	return c, nil
}
