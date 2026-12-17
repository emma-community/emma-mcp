package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRegistryJSON(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"flag", []string{"registry-json", "--resource-url", "https://mcp.emma.ms/mcp"}, nil, "https://mcp.emma.ms/mcp"},
		{"environment", []string{"registry-json"}, map[string]string{EnvResourceURL: "https://env.emma.ms/mcp"}, "https://env.emma.ms/mcp"},
		{"flag wins", []string{"registry-json", "--resource-url", "https://flag.emma.ms/mcp"},
			map[string]string{EnvResourceURL: "https://env.emma.ms/mcp"}, "https://flag.emma.ms/mcp"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut strings.Builder
			a := &App{Stdout: &out, Stderr: &errOut, Getenv: env(tt.env), Version: "v0.1.0"}
			if code := a.Run(t.Context(), tt.args); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			var doc struct {
				Schema  string `json:"$schema"`
				Name    string `json:"name"`
				Version string `json:"version"`
				Remotes []struct {
					Type, URL string
				} `json:"remotes"`
			}
			if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
				t.Fatalf("%v: %s", err, out.String())
			}
			if doc.Name != "ms.emma/mcp" || doc.Version != "v0.1.0" || len(doc.Remotes) != 1 || doc.Remotes[0].URL != tt.want ||
				!strings.Contains(doc.Schema, "2025-12-11") {
				t.Errorf("server.json %s", out.String())
			}
		})
	}
}

func TestRegistryJSON_Errors(t *testing.T) {
	for _, tt := range []struct {
		name, version string
		args          []string
		want          string
	}{
		{"no URL", "v0.1.0", []string{"registry-json"}, "set --resource-url"},
		{"devel build", "", []string{"registry-json", "--resource-url", "https://mcp.emma.ms/mcp"}, "(devel)"},
		{"plain http", "v0.1.0", []string{"registry-json", "--resource-url", "http://mcp.emma.ms/mcp"}, "want https"},
		{"stray argument", "v0.1.0", []string{"registry-json", "x"}, "unknown command"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut strings.Builder
			a := &App{Stdout: &out, Stderr: &errOut, Getenv: env(nil), Version: tt.version}
			if code := a.Run(t.Context(), tt.args); code != 1 || !strings.Contains(errOut.String(), tt.want) || out.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q; want 1 and %q", code, out.String(), errOut.String(), tt.want)
			}
		})
	}
}
