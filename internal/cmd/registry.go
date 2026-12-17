package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/discovery"
)

func (a *App) registryJSONCmd() *cobra.Command {
	var resourceURL string
	c := &cobra.Command{
		Use:   "registry-json",
		Short: "Print the MCP Registry server.json of this build",
		Long: `Print the server.json this build publishes to the official MCP Registry
(schema 2025-12-11), for the release workflow: name ms.emma/mcp, the
version of this build and one streamable-http remote at --resource-url.

The resource URL must be absolute https without query or fragment; plain
http is accepted only for localhost and loopback addresses. A build without
a version ("(devel)") refuses: build with the version stamped in.

Environment (a flag wins):
  EMMA_MCP_RESOURCE_URL  --resource-url  (required)`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			u := or(resourceURL, a.Getenv(EnvResourceURL))
			if u == "" {
				return fmt.Errorf("set --resource-url (or %s)", EnvResourceURL)
			}
			d, err := discovery.New(a.version(), u)
			if err != nil {
				return err
			}
			_, err = a.Stdout.Write(d.ServerJSON())
			return err
		},
	}
	c.Flags().StringVar(&resourceURL, "resource-url", "", "the MCP endpoint's public URL, as serve takes it (e.g. https://mcp.example.com/mcp)")
	return c
}

// version is the version of this build.
func (a *App) version() string {
	if a.Version != "" {
		return a.Version
	}
	return buildinfo.Version()
}
