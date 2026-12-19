// Package cmd is the emma-mcp command line: `emma-mcp stdio` serves the
// tools over stdin and stdout, `emma-mcp serve` over Streamable HTTP,
// `emma-mcp login` and `logout` keep the user's own sign-in for stdio,
// `emma-mcp registry-json` prints the MCP Registry server.json,
// `emma-mcp version` prints the versions.
package cmd

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/oauth"
)

// App is one run of the command line, with its streams and environment.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// HTTPClient, when set, carries every API request (tests).
	HTTPClient *http.Client
	// Ready, when set, is told the address `serve` listens on (tests).
	Ready func(net.Addr)
	// Store, when set, keeps the user's sign-in instead of the system
	// keychain with its file fallback (tests).
	Store auth.Store
	// Contour, when set, looks up a contour instead of
	// [oauth.LookupContour] (tests point it at a fake issuer).
	Contour func(name string) (oauth.Contour, error)
	// Open, when set, opens the sign-in URL instead of the system browser
	// (tests).
	Open func(url string) error
	// LoginTimeout, when set, bounds the wait for the browser instead of
	// [oauth.DefaultLoginTimeout] (tests).
	LoginTimeout time.Duration
	// RevokeTimeout, when set, bounds a best-effort revocation instead of
	// 10 s (tests).
	RevokeTimeout time.Duration
	// Version, when set, is the build's version instead of
	// [buildinfo.Version] (tests).
	Version string

	// keyring is the keychain of the default store; nil is the system
	// keychain. Tests inject theirs here.
	keyring      auth.Keychain
	storeOnce    sync.Once
	defaultStore auth.Store
}

// Main runs the command line of the process and returns its exit code.
func Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &App{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv}
	return a.Run(ctx, os.Args[1:])
}

// Run runs the command line args and returns the exit code: 0, or 1 when the
// command could not start or the transport failed.
func (a *App) Run(ctx context.Context, args []string) int {
	root := a.root()
	root.SetArgs(args)
	root.SetIn(a.Stdin)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintln(a.Stderr, "emma-mcp:", err)
		return 1
	}
	return 0
}

func (a *App) root() *cobra.Command {
	root := &cobra.Command{
		Use:   "emma-mcp",
		Short: "MCP server for the emma cloud platform",
		Long: `emma-mcp exposes the emma customer API (new architecture) as MCP tools.

  emma-mcp stdio     serve one MCP client over stdin and stdout, as you
                     (emma-mcp login) or as the service app of an emma
                     CLI v3 context
  emma-mcp login     sign in to emma in the browser, for stdio
  emma-mcp logout    sign out and forget the stored sign-in
  emma-mcp serve     serve MCP over Streamable HTTP, as the signed-in
                     portal user of each request (OAuth)
  emma-mcp registry-json
                     print the MCP Registry server.json of this build`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(a.stdioCmd(), a.loginCmd(), a.logoutCmd(), a.serveCmd(), a.registryJSONCmd(), a.versionCmd())
	return root
}

func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the emma-mcp and SDK versions",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			bi := buildinfo.Read()
			_, err := fmt.Fprintf(a.Stdout, "emma-mcp\t%s\nemma-go-sdk-v3\t%s\ngo\t%s\n", bi.Version, emma.Version(), bi.GoVersion)
			if err == nil && bi.Commit != "" {
				_, err = fmt.Fprintf(a.Stdout, "commit\t%s\n", bi.Commit)
			}
			return err
		},
	}
}

// store is where the user's sign-in is kept: the system keychain, else
// a file, warned about once per run on stderr.
func (a *App) store() auth.Store {
	if a.Store != nil {
		return a.Store
	}
	a.storeOnce.Do(func() {
		keyring := a.keyring
		if keyring == nil {
			keyring = auth.NewKeyringStore()
		}
		a.defaultStore = auth.NewFallbackStore(keyring, auth.NewFileStore(), a.Stderr)
	})
	return a.defaultStore
}

// contour looks up the contour called name.
func (a *App) contour(name string) (oauth.Contour, error) {
	if a.Contour != nil {
		return a.Contour(name)
	}
	return oauth.LookupContour(name)
}

// nopWriteCloser leaves the writer open when the transport closes: stdout
// belongs to the process.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
