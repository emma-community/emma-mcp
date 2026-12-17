package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
	"github.com/emma-community/emma-mcp/internal/server"
)

func (a *App) stdioCmd() *cobra.Command {
	var in stdioInputs
	var readOnly bool
	c := &cobra.Command{
		Use:   "stdio",
		Short: "Serve MCP over stdin and stdout",
		Long: `Serve MCP over stdin and stdout, for an MCP client that starts the server
itself (Claude Code: claude mcp add emma -- emma-mcp stdio).

The tools act as you, signed in with emma-mcp login, or as the service app
of a context of the emma CLI v3 config file (~/.emma/v3/config.yaml, or
--config, or $EMMA_CONFIG). The first that applies wins:

  1. EMMA_CLIENT_ID or EMMA_CLIENT_SECRET is set: the service app of the
     environment (laid over the context, field by field)
  2. --context or $EMMA_CONTEXT names a context: its service app
  3. you are signed in to the contour (--contour, else the current
     context's, else prod): you
  4. the current context has a client id or secret: its service app
  5. otherwise you, not signed in: every call says how to sign in

EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL and EMMA_PROJECT_GROUP_ID win
over the file, field by field. The mode chosen is printed once on stderr.

Logs go to stderr; stdout carries only MCP messages.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv, err := a.stdioServer(cmd.Context(), in, server.Options{ReadOnly: readOnly})
			if err != nil {
				return err
			}
			t := &mcp.IOTransport{Reader: io.NopCloser(a.Stdin), Writer: nopWriteCloser{a.Stdout}}
			err = srv.Run(cmd.Context(), t)
			if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
				return nil
			}
			return err
		},
	}
	f := c.Flags()
	f.StringVar(&in.config, "config", "", "config file (default: $EMMA_CONFIG or ~/.emma/v3/config.yaml)")
	f.StringVar(&in.context, "context", "", "config context to use (default: $EMMA_CONTEXT or the current context)")
	f.StringVar(&in.contour, "contour", "", "contour of your sign-in: dev, staging or prod (default: the current context's, else prod)")
	f.BoolVar(&readOnly, "read-only", false, "expose only the tools that read; hide every tool that writes")
	return c
}

// stdioInputs are the flags that choose whom stdio acts as.
type stdioInputs struct {
	config, context, contour string
}

// stdioServer returns the server stdio runs, acting as the identity
// [App.stdioIdentity] chose, and prints that identity once on stderr.
func (a *App) stdioServer(ctx context.Context, in stdioInputs, opts server.Options) (*mcp.Server, error) {
	id, err := a.stdioIdentity(in)
	if err != nil {
		return nil, err
	}
	if id.user == nil {
		a.note("acting as service app %s", or(id.service.ClientID, "(no client id set)"))
		return server.New(auth.NewServiceApp(id.service, a.HTTPClient), opts), nil
	}
	u := id.user
	realm := oauth.Realm{Contour: u.contour, HTTP: a.HTTPClient}
	dir := auth.NewLocalUsers(auth.NewUserTokens(realm, a.store(), a.Stderr), u.settings, a.HTTPClient)
	if !u.signedIn {
		a.note("not signed in to %s: every call fails until you run `emma-mcp login --contour %s`, "+
			"or set %s and %s for service-app mode", u.contour.Issuer, u.contour.Name, emma.EnvClientID, emma.EnvClientSecret)
		return server.NewLocal(dir, opts), nil
	}
	who, err := dir.User(ctx)
	if err != nil {
		a.note("acting as the user signed in to %s; the sign-in does not work now: %v", u.contour.Issuer, err)
	} else {
		a.note("acting as %s (%s)", who.Email, u.contour.Issuer)
	}
	return server.NewLocal(dir, opts), nil
}

// identity is whom stdio acts as: a service app, or the user of a
// contour.
type identity struct {
	service config.Settings
	// user is set when stdio acts as the user.
	user *userIdentity
}

// userIdentity is the user stdio acts as.
type userIdentity struct {
	contour oauth.Contour
	// settings is the resolved current context; its API URL must be the
	// contour's.
	settings config.Settings
	// signedIn: a usable login was stored when stdio started.
	signedIn bool
}

// stdioIdentity chooses whom stdio acts as (L4), the first that applies:
// service-app credentials in the environment; a context named explicitly;
// a usable stored login; service-app credentials in the current context;
// else the user, not signed in. A store that cannot be read is no usable
// login: one line on stderr, then the steps after it.
func (a *App) stdioIdentity(in stdioInputs) (identity, error) {
	cfg, err := config.Load(config.Path(in.config, a.Getenv))
	if err != nil {
		return identity{}, err
	}
	if a.Getenv(emma.EnvClientID) != "" || a.Getenv(emma.EnvClientSecret) != "" ||
		in.context != "" || a.Getenv(config.EnvContext) != "" {
		s, err := config.Resolve(cfg, in.context, a.Getenv)
		return identity{service: s}, err
	}
	s, err := config.Resolve(cfg, "", a.Getenv)
	if err != nil {
		return identity{}, err
	}
	c, err := a.stdioContour(in, s)
	switch {
	case err != nil && in.contour != "":
		return identity{}, err
	case err != nil:
		// The context's contour is not a standard one: no user login there.
		return identity{service: s}, nil //nolint:nilerr // that context is its service app's
	}
	if a.signedIn(c) {
		return identity{user: &userIdentity{contour: c, settings: s, signedIn: true}}, nil
	}
	if s.ClientID != "" || s.ClientSecret != "" {
		return a.contextServiceApp(in, s, c)
	}
	return identity{user: &userIdentity{contour: c, settings: s}}, nil
}

// contextServiceApp is the current context's service app (L4 row 4). With
// --contour it must run on that contour: a service app that connects
// anywhere else is a USAGE error naming both.
func (a *App) contextServiceApp(in stdioInputs, s config.Settings, c oauth.Contour) (identity, error) {
	if in.contour == "" {
		return identity{service: s}, nil
	}
	own, err := a.contextContour(s)
	var where string
	var custom *customAPIError
	switch {
	case err == nil && own.Name == c.Name:
		return identity{service: s}, nil
	case err == nil:
		where = "is on " + own.Name
	case errors.As(err, &custom):
		where = "uses the custom API URL " + custom.url
	default:
		where = "is on " + s.Contour
	}
	return identity{}, errclass.Usagef("--contour %s: no usable sign-in to %s, and the current context %s %s; "+
		"run `emma-mcp login --contour %s` or pass --context", c.Name, c.Name, s.Context, where, c.Name)
}

// stdioContour is the contour stdio signs in to: --contour, else the
// context's (L6). A context on a custom API URL keeps its contour field's
// ("" is prod): no user login works there, and user mode says so.
func (a *App) stdioContour(in stdioInputs, s config.Settings) (oauth.Contour, error) {
	if in.contour != "" {
		return a.contour(in.contour)
	}
	c, err := a.contextContour(s)
	if errors.As(err, new(*customAPIError)) {
		return a.contour(s.Contour)
	}
	return c, err
}

// signedIn reports whether a usable login to c is stored; a store that
// cannot say is one line on stderr.
func (a *App) signedIn(c oauth.Contour) bool {
	_, err := a.store().Load(c.Issuer)
	if err != nil && !errors.Is(err, auth.ErrNotSignedIn) {
		a.note("no usable stored login for %s: %v", c.Issuer, auth.StoreHint(err, c.Name))
	}
	return err == nil
}

// note writes one line to stderr.
func (a *App) note(format string, args ...any) {
	_, _ = fmt.Fprintf(a.Stderr, "emma-mcp: "+format+"\n", args...)
}
