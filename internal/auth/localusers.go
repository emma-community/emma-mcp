package auth

import (
	"context"
	"net/http"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
)

// LocalUsers is the [Directory] of local mode (`emma-mcp stdio` after
// `emma-mcp login`): every call acts as the one user signed in on this
// machine, with the access tokens of [UserTokens]. The project of a scoped
// call is looked up in the user's project list, read once and kept
// ([projectCache]); emma_projects_list reads it again.
type LocalUsers struct {
	tokens   *UserTokens
	api      apiClients
	projects projectCache
	// refuse, when set, is the error of every call: user login works with
	// the standard contours only.
	refuse error
}

// NewLocalUsers returns the directory of the user of tokens, on the API of
// the tokens' contour. s is the resolved CLI context: an API URL in it that
// is not the contour's makes every call a USAGE error. hc, when not nil,
// carries every API request.
func NewLocalUsers(tokens *UserTokens, s config.Settings, hc *http.Client) *LocalUsers {
	c := tokens.realm.Contour
	u := &LocalUsers{tokens: tokens, api: apiClients{settings: config.Settings{APIURL: c.APIURL}, http: hc, client: oauth.ClientID}}
	if s.APIURL != "" && !oauth.SameAPIURL(s.APIURL, c.APIURL) {
		u.refuse = refusal(s.APIURL, c.Name)
	}
	return u
}

// refusal is the USAGE error of a login to contour on a context whose API
// URL is apiURL, not the contour's.
func refusal(apiURL, contour string) error {
	if k, ok := oauth.ContourOfAPIURL(apiURL); ok {
		return errclass.Usagef("the context's API URL is the %s API, but this login is for %s: "+
			"pass --contour %s or drop api-url / EMMA_API_URL", k.Name, contour, k.Name)
	}
	return errclass.Usagef("user login works with the standard contours; use a service app for a custom API URL (%s)", apiURL)
}

// Client returns a client acting as the user, in the project ctx carries
// when it carries one. An unknown project is a NOT_FOUND tool error whose
// hint names emma_projects_list; the list is not read again for it.
func (u *LocalUsers) Client(ctx context.Context) (*emma.Client, error) {
	if u.refuse != nil {
		return nil, u.refuse
	}
	raw, scoped := projectFrom(ctx)
	if !scoped {
		return u.api.plain(ctx, u.tokens)
	}
	return u.api.inProject(ctx, u.tokens, raw, func(ctx context.Context, c claims, plain *emma.Client) ([]emma.Project, error) {
		return u.projects.get(ctx, keyOf(c), plain.Projects)
	})
}

// Projects reads the user's project list and keeps it for the scoped calls.
func (u *LocalUsers) Projects(ctx context.Context) ([]emma.Project, error) {
	return u.listProjects(ctx, u.projects.refresh)
}

// CachedProjects returns the user's project list as kept, reading it when
// none is kept.
func (u *LocalUsers) CachedProjects(ctx context.Context) ([]emma.Project, error) {
	return u.listProjects(ctx, u.projects.get)
}

// listProjects lists the user's projects through one of the cache's ways.
func (u *LocalUsers) listProjects(ctx context.Context,
	way func(context.Context, listKey, func(context.Context) ([]emma.Project, error)) ([]emma.Project, error),
) ([]emma.Project, error) {
	if u.refuse != nil {
		return nil, u.refuse
	}
	c, err := u.claims(ctx)
	if err != nil {
		return nil, err
	}
	plain, err := u.api.plain(ctx, u.tokens)
	if err != nil {
		return nil, err
	}
	return way(ctx, keyOf(c), plain.Projects)
}

// User says who the user is: the claims of their access token. Local mode
// has no MCP scopes: what the user may do is their platform role.
func (u *LocalUsers) User(ctx context.Context) (User, error) {
	if u.refuse != nil {
		return User{}, u.refuse
	}
	c, err := u.claims(ctx)
	if err != nil {
		return User{}, err
	}
	return User{CompanyID: c.CompanyGlobalID, UserID: c.UID, Email: c.Email}, nil
}

// claims are the claims of the user's current access token.
func (u *LocalUsers) claims(ctx context.Context) (claims, error) {
	token, err := u.tokens.Token(ctx)
	if err != nil {
		return claims{}, err
	}
	return platformClaims(token)
}

// keyOf is the cache key of the user whose claims are c.
func keyOf(c claims) listKey { return listKey{uid: c.UID, company: c.CompanyGlobalID} }
