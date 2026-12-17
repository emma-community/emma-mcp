package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/remote"
)

// Environment of `emma-mcp serve`. A flag wins over its variable; the
// exchange client's secret is read from the environment only, so that it
// never shows in a process list.
const (
	EnvListen               = "EMMA_MCP_LISTEN"
	EnvResourceURL          = "EMMA_MCP_RESOURCE_URL"
	EnvIssuerURL            = "EMMA_MCP_ISSUER_URL"
	EnvContour              = "EMMA_MCP_CONTOUR"
	EnvExchangeClientID     = "EMMA_MCP_EXCHANGE_CLIENT_ID"
	EnvExchangeClientSecret = "EMMA_MCP_EXCHANGE_CLIENT_SECRET" //nolint:gosec // the variable's name, not a secret
)

// Defaults of `emma-mcp serve`.
const (
	defaultListen           = ":8080"
	defaultExchangeClientID = "emma-mcp-server"
	// shutdownGrace is how long in-flight requests may finish after SIGTERM.
	shutdownGrace = 20 * time.Second
)

func (a *App) serveCmd() *cobra.Command {
	var listen, resourceURL, issuerURL, apiURL, contour string
	var readOnly bool
	c := &cobra.Command{
		Use:   "serve",
		Short: "Serve MCP over Streamable HTTP, as the signed-in user",
		Long: `Serve MCP over Streamable HTTP (stateless) at the path of --resource-url, as an
OAuth 2.1 resource server. MCP clients sign in at the portal's Keycloak
(--issuer-url) as the public client emma-mcp; the server accepts only access
tokens whose audience is --resource-url, and calls the platform with a token
it gets by token exchange as the confidential client emma-mcp-server.

  /mcp                                     MCP endpoint (bearer token)
  /.well-known/oauth-protected-resource    protected-resource metadata
  /healthz                                 liveness, no sign-in

Environment (a flag wins):
  EMMA_MCP_LISTEN                  --listen        (default :8080)
  EMMA_MCP_RESOURCE_URL            --resource-url  (required)
  EMMA_MCP_ISSUER_URL              --issuer-url    (required)
  EMMA_API_URL                     --api-url
  EMMA_MCP_CONTOUR                 --contour       (dev, staging or prod)
  EMMA_MCP_EXCHANGE_CLIENT_ID      default emma-mcp-server
  EMMA_MCP_EXCHANGE_CLIENT_SECRET  required; environment only

Logs go to stderr as JSON; they never carry a token or a secret. SIGTERM
stops accepting requests and lets running ones finish.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg := remote.Config{
				ResourceURL:          or(resourceURL, a.Getenv(EnvResourceURL)),
				IssuerURL:            or(issuerURL, a.Getenv(EnvIssuerURL)),
				ExchangeClientID:     or(a.Getenv(EnvExchangeClientID), defaultExchangeClientID),
				ExchangeClientSecret: a.Getenv(EnvExchangeClientSecret),
				API:                  config.Settings{APIURL: or(apiURL, a.Getenv(emma.EnvAPIURL)), Contour: or(contour, a.Getenv(EnvContour))},
				ReadOnly:             readOnly,
				HTTPClient:           a.HTTPClient,
				Logger:               slog.New(slog.NewJSONHandler(a.Stderr, nil)),
			}
			if cfg.ResourceURL == "" || cfg.IssuerURL == "" {
				return fmt.Errorf("set --resource-url and --issuer-url (or %s and %s)", EnvResourceURL, EnvIssuerURL)
			}
			if cfg.ExchangeClientSecret == "" {
				return fmt.Errorf("set %s: the secret of the token-exchange client %s", EnvExchangeClientSecret, cfg.ExchangeClientID)
			}
			return a.serve(cmd.Context(), or(listen, a.Getenv(EnvListen), defaultListen), cfg)
		},
	}
	f := c.Flags()
	f.StringVar(&listen, "listen", "", "address to listen on (default $"+EnvListen+" or "+defaultListen+")")
	f.StringVar(&resourceURL, "resource-url", "", "the MCP endpoint's public URL, the audience of every token (e.g. https://mcp.example.com/mcp)")
	f.StringVar(&issuerURL, "issuer-url", "", "the authorization server: the portal's Keycloak realm URL (…/realms/emma)")
	f.StringVar(&apiURL, "api-url", "", "emma API base URL with its /external prefix (default $"+emma.EnvAPIURL+")")
	f.StringVar(&contour, "contour", "", "emma environment when no API URL is set: dev, staging or prod")
	f.BoolVar(&readOnly, "read-only", false, "expose only the tools that read, whatever the user's scopes")
	return c
}

// serve listens on addr and serves cfg until ctx ends, then shuts down
// gracefully.
func (a *App) serve(ctx context.Context, addr string, cfg remote.Config) error {
	h, err := remote.NewHandler(ctx, cfg)
	if err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelWarn)}
	cfg.Logger.Info("listening", "addr", ln.Addr().String(), "resource", cfg.ResourceURL, "issuer", cfg.IssuerURL, "readOnly", cfg.ReadOnly)
	if a.Ready != nil {
		a.Ready(ln.Addr())
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	cfg.Logger.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return err
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// or returns the first of vs that is not empty.
func or(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
