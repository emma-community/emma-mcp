// Package config reads the emma CLI v3 config file and resolves the settings
// the server talks to the API with.
//
// Copied from emma-cli-v3 internal/config (origin/main ec5c3bd), read side
// only: emma-mcp never writes the file. Service-app credentials and contexts
// are managed with the CLI (`emma auth login`, `emma config use-context`);
// a user's own sign-in (`emma-mcp login`) is kept in the system keychain,
// not here.
//
// The file is ~/.emma/v3/config.yaml. It holds named contexts and the current
// one:
//
//	current-context: dev
//	contexts:
//	  - name: dev
//	    contour: dev
//	    client-id: …
//	    client-secret: …
//	    project-group: …   # optional, skips the group lookup
//	    api-url: …         # optional, overrides the contour
//
// The environment wins over the file, field by field, with the SDK's
// variable names: EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL and
// EMMA_PROJECT_GROUP_ID (see [Resolve]).
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// EnvConfig names an alternative config file; the --config flag wins over it.
const EnvConfig = "EMMA_CONFIG"

// EnvContext names the context to use; the --context flag wins over it. The
// CLI has no such variable: an MCP client starts the server with a fixed
// command line, and an environment entry is easier to set per client.
const EnvContext = "EMMA_CONTEXT"

// Config is the content of the config file.
type Config struct {
	CurrentContext string    `yaml:"current-context"`
	Contexts       []Context `yaml:"contexts"`
}

// Context is one named set of credentials and the environment they belong to.
type Context struct {
	Name         string `yaml:"name"`
	Contour      string `yaml:"contour,omitempty"`
	APIURL       string `yaml:"api-url,omitempty"`
	ClientID     string `yaml:"client-id"`
	ClientSecret string `yaml:"client-secret"`
	ProjectGroup string `yaml:"project-group,omitempty"`
}

// Path returns the config file to use: flag when set, else $EMMA_CONFIG,
// else ~/.emma/v3/config.yaml.
func Path(flag string, getenv func(string) string) string {
	if flag != "" {
		return flag
	}
	if p := getenv(EnvConfig); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".emma", "v3", "config.yaml")
	}
	return filepath.Join(home, ".emma", "v3", "config.yaml")
}

// Load reads the config at path; a missing file is an empty config.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path is the user's own config file
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	return &cfg, nil
}

// Context returns the context called name, or nil.
func (c *Config) Context(name string) *Context {
	for i := range c.Contexts {
		if c.Contexts[i].Name == name {
			return &c.Contexts[i]
		}
	}
	return nil
}
