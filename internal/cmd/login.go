package cmd

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/oauth"
)

func (a *App) loginCmd() *cobra.Command {
	var contour, configPath string
	var noBrowser bool
	c := &cobra.Command{
		Use:   "login",
		Short: "Sign in to emma in the browser, for stdio",
		Long: `Sign in to emma in the browser as yourself; emma-mcp stdio then acts as you,
with your platform role, and needs no service app.

The sign-in is for the contour --contour names, else the current context's
(emma CLI v3 config), else prod. It opens the contour's portal sign-in
page in the browser (--no-browser only prints its URL) and waits for the
answer on a loopback port. What is kept is the refresh token of the sign-in,
` + keptIn() + `;
emma-mcp logout removes it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			open := a.Open
			if open == nil {
				open = openBrowser(cmd.Context())
			}
			if noBrowser {
				open = nil
			}
			return a.login(cmd.Context(), target{contour: contour, config: configPath}, open)
		},
	}
	c.Flags().StringVar(&contour, "contour", "", "dev, staging or prod (default: the current context's, else prod)")
	c.Flags().StringVar(&configPath, "config", "", "config file of the default contour (default: $EMMA_CONFIG or ~/.emma/v3/config.yaml)")
	c.Flags().BoolVar(&noBrowser, "no-browser", false, "print the sign-in URL only; do not open a browser")
	return c
}

func (a *App) logoutCmd() *cobra.Command {
	var contour, configPath string
	c := &cobra.Command{
		Use:   "logout",
		Short: "Sign out and forget the stored sign-in",
		Long: `Sign out of emma: revoke the stored sign-in of the contour (--contour, else
the current context's, else prod) and remove it from where it is kept:
` + keptIn() + `.
The stored sign-in is removed even when revoking fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.logout(cmd.Context(), target{contour: contour, config: configPath})
		},
	}
	c.Flags().StringVar(&contour, "contour", "", "dev, staging or prod (default: the current context's, else prod)")
	c.Flags().StringVar(&configPath, "config", "", "config file of the default contour (default: $EMMA_CONFIG or ~/.emma/v3/config.yaml)")
	return c
}

// keptIn says where the sign-in is kept, for the help of login and logout.
func keptIn() string {
	dir, err := auth.LoginsDir()
	if err != nil {
		dir = "<UserConfigDir>/emma-mcp/logins"
	}
	return "in the system keychain (service emma-mcp, one entry per contour), or, on a\n" +
		"machine with no keychain, in a file readable only by your user\n(" + dir + ")"
}

// target is what login and logout act on: the --contour and --config
// flags.
type target struct {
	contour, config string
}

// resolve returns the contour of login and logout: --contour, else the
// current context's ([App.contextContour]); and the resolved current context. The
// config is needed for the default contour only: with --contour a config
// that cannot be read leaves the context empty.
func (a *App) resolve(t target) (oauth.Contour, config.Settings, error) {
	s, err := a.currentContext(t.config)
	if t.contour != "" {
		c, cerr := a.contour(t.contour)
		return c, s, cerr
	}
	if err != nil {
		return oauth.Contour{}, config.Settings{}, err
	}
	c, err := a.contextContour(s)
	var custom *customAPIError
	if errors.As(err, &custom) {
		return oauth.Contour{}, config.Settings{}, errclass.Usagef("%v: pass --contour", err)
	}
	return c, s, err
}

// contextContour is the contour of the resolved context s, the one rule for
// it (L6): the API URL decides when set, the standard contour whose API it
// is, else a [customAPIError]; only without one does the contour field
// decide ("" is prod).
func (a *App) contextContour(s config.Settings) (oauth.Contour, error) {
	if s.APIURL == "" {
		return a.contour(s.Contour)
	}
	if c, ok := oauth.ContourOfAPIURL(s.APIURL); ok {
		return a.contour(c.Name)
	}
	return oauth.Contour{}, &customAPIError{context: s.Context, url: s.APIURL}
}

// customAPIError is a context on an API URL of no standard contour.
type customAPIError struct{ context, url string }

func (e *customAPIError) Error() string {
	if e.context == "" {
		return fmt.Sprintf("the API URL %s (no current context) is not a standard contour's", e.url)
	}
	return fmt.Sprintf("the current context %s uses the custom API URL %s", e.context, e.url)
}

// currentContext resolves the current context of the config file at path
// ("" is the default file).
func (a *App) currentContext(path string) (config.Settings, error) {
	cfg, err := config.Load(config.Path(path, a.Getenv))
	if err != nil {
		return config.Settings{}, err
	}
	s, err := config.Resolve(cfg, "", a.Getenv)
	if err != nil {
		return config.Settings{}, err
	}
	return s, nil
}

// login signs the user in and stores the sign-in, in place of the ones
// stored before, which it then revokes. Nothing is stored when the sign-in
// fails or its tokens are not usable. A revocation ends the whole Keycloak
// session, so none takes the sid of the sign-in that stays in use: the new
// one once it is stored, the one Load returned before when it is not.
func (a *App) login(ctx context.Context, tg target, open func(string) error) error {
	c, s, err := a.resolve(tg)
	if err != nil {
		return err
	}
	store := a.store()
	_, err = store.Load(c.Issuer)
	switch {
	case err == nil, errors.Is(err, auth.ErrNotSignedIn), errors.Is(err, auth.ErrUnreadable):
	case errors.Is(err, auth.ErrNewerLogin):
		return err
	case errors.As(err, new(*auth.FileReadError)):
		return err
	default:
		return fmt.Errorf("cannot use the system keychain (%w): use a service app instead, set %s and %s",
			err, emma.EnvClientID, emma.EnvClientSecret)
	}
	realm := oauth.Realm{Contour: c, HTTP: a.HTTPClient}
	t, err := realm.Login(ctx, oauth.LoginOptions{Open: open, Out: a.Stderr, Timeout: a.LoginTimeout})
	if err != nil {
		return err
	}
	if err := t.Usable(); err != nil {
		a.revoke(ctx, realm, t.Refresh, "the refused sign-in")
		return err
	}
	inUse, err := store.Load(c.Issuer)
	joinsInUse := err == nil && inUse.SID == t.SID
	olds := store.Sessions(c.Issuer)
	signIn := auth.Session{RefreshToken: t.Refresh, SID: t.SID}
	if err := store.Save(c.Issuer, signIn); err != nil {
		// The only sign-in that survives a failed save is the one Load
		// returned before: revoking a token of its sid would end it. Any
		// other of t's sid, such as a keychain entry the file hid, which
		// the save overwrote, is stored nowhere now, so t is revoked. The
		// store is not read again after the failure: a keychain that just
		// failed can fail the read too, so a new token the keychain may
		// still hold is revoked (the next login replaces it).
		if !joinsInUse {
			a.revoke(ctx, realm, t.Refresh, "the sign-in that could not be stored")
		}
		return fmt.Errorf("could not store the sign-in: %w", err)
	}
	for _, old := range olds {
		if !endsOneOf(old.SID, signIn) {
			a.revoke(ctx, realm, old.RefreshToken, "the previous sign-in")
		}
	}
	_, _ = fmt.Fprintf(a.Stdout, "Signed in as %s (%s)\n", t.Identity().Email, c.Issuer)
	if a.Getenv(emma.EnvClientID) != "" || a.Getenv(emma.EnvClientSecret) != "" || s.ClientID != "" || s.ClientSecret != "" {
		a.note("service-app credentials are set too: stdio will act as you unless you pass --context or set %s/%s",
			emma.EnvClientID, emma.EnvClientSecret)
	}
	return nil
}

// endsOneOf reports whether revoking a refresh token of the SSO session sid
// ends one of sessions: a revocation ends the whole Keycloak session, so
// every sign-in of that sid with it (a login inside the SSO session of
// another keeps its sid).
func endsOneOf(sid string, sessions ...auth.Session) bool {
	for _, s := range sessions {
		if s.SID == sid {
			return true
		}
	}
	return false
}

// logout revokes and removes the stored sign-in of the contour. Not being
// signed in is no error.
func (a *App) logout(ctx context.Context, tg target) error {
	c, _, err := a.resolve(tg)
	if err != nil {
		return err
	}
	store := a.store()
	_, err = store.Load(c.Issuer)
	switch {
	case errors.Is(err, auth.ErrNotSignedIn):
		_, _ = fmt.Fprintf(a.Stdout, "Not signed in to %s\n", c.Issuer)
		return nil
	case err != nil && !errors.Is(err, auth.ErrUnreadable):
		return err
	}
	// Every readable session is revoked, not only the one Load returned:
	// an unreadable entry has none, and the entry is still removed.
	realm := oauth.Realm{Contour: c, HTTP: a.HTTPClient}
	for _, s := range store.Sessions(c.Issuer) {
		a.revoke(ctx, realm, s.RefreshToken, "the sign-in")
	}
	err = store.Delete(c.Issuer)
	switch {
	case errors.Is(err, auth.ErrNotSignedIn):
		_, _ = fmt.Fprintf(a.Stdout, "Not signed in to %s\n", c.Issuer)
		return nil
	case err != nil:
		return fmt.Errorf("could not remove the stored sign-in: %w", err)
	}
	_, _ = fmt.Fprintf(a.Stdout, "Signed out of %s\n", c.Issuer)
	return nil
}

// revokeBudget bounds a best-effort revocation: an issuer that does not
// answer must not hold up a logout.
const revokeBudget = 10 * time.Second

// revoke revokes refreshToken, best effort: a failure is one line on
// stderr.
func (a *App) revoke(ctx context.Context, realm oauth.Realm, refreshToken, what string) {
	if refreshToken == "" {
		return
	}
	budget := a.RevokeTimeout
	if budget == 0 {
		budget = revokeBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := realm.Revoke(ctx, refreshToken); err != nil {
		a.note("could not revoke %s: %v", what, err)
	}
}

// openBrowser returns the opener of a URL in the system browser.
func openBrowser(ctx context.Context) func(string) error {
	return func(url string) error {
		name, args := "xdg-open", []string{url}
		switch runtime.GOOS {
		case "darwin":
			name = "open"
		case "windows":
			name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
		}
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the URL is the sign-in page this process built
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
}
