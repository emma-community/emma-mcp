package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestPath(t *testing.T) {
	if got := Path("/x/flag.yaml", env(map[string]string{EnvConfig: "/x/env.yaml"})); got != "/x/flag.yaml" {
		t.Errorf("flag: %s", got)
	}
	if got := Path("", env(map[string]string{EnvConfig: "/x/env.yaml"})); got != "/x/env.yaml" {
		t.Errorf("env: %s", got)
	}
	if got := Path("", env(nil)); !strings.HasSuffix(got, filepath.Join(".emma", "v3", "config.yaml")) {
		t.Errorf("default: %s", got)
	}
}

func TestLoad_Missing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "none.yaml"))
	if err != nil || cfg.CurrentContext != "" || len(cfg.Contexts) != 0 {
		t.Fatalf("got %+v, %v", cfg, err)
	}
}

func TestLoad_Errors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("contexts: [:"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "parsing config") {
		t.Errorf("bad yaml: %v", err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "reading config") {
		t.Errorf("directory: %v", err)
	}
}

// TestLoad_CLIFile: a file the CLI wrote reads back field by field.
func TestLoad_CLIFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "current-context: dev\ncontexts:\n  - name: dev\n    contour: dev\n    client-id: id\n    client-secret: s\n    project-group: g\n    api-url: http://x/external\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Context{Name: "dev", Contour: "dev", APIURL: "http://x/external", ClientID: "id", ClientSecret: "s", ProjectGroup: "g"}
	if cfg.CurrentContext != "dev" || cfg.Context("dev") == nil || *cfg.Context("dev") != want {
		t.Errorf("got %+v", cfg)
	}
	if cfg.Context("z") != nil {
		t.Error("unknown context found")
	}
}

func TestResolve_EnvOverFile(t *testing.T) {
	g1, g2 := uuid.New(), uuid.New()
	cfg := &Config{CurrentContext: "dev", Contexts: []Context{
		{Name: "dev", Contour: "dev", ClientID: "file-id", ClientSecret: "file-secret", ProjectGroup: g1.String()},
		{Name: "other", Contour: "prod", APIURL: "https://gw.example/external", ClientID: "o-id", ClientSecret: "o-secret"},
	}}

	s, err := Resolve(cfg, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Context: "dev", Contour: "dev", ClientID: "file-id", ClientSecret: "file-secret", ProjectGroup: g1}
	if s != want {
		t.Errorf("file only: %+v", s)
	}

	s, err = Resolve(cfg, "", env(map[string]string{
		"EMMA_CLIENT_ID": "env-id", "EMMA_CLIENT_SECRET": "env-secret",
		"EMMA_API_URL": "http://localhost:1/external", "EMMA_PROJECT_GROUP_ID": g2.String(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	want = Settings{Context: "dev", Contour: "dev", APIURL: "http://localhost:1/external", ClientID: "env-id", ClientSecret: "env-secret", ProjectGroup: g2}
	if s != want {
		t.Errorf("env over file: %+v", s)
	}

	// Field by field: only the secret comes from the environment.
	s, _ = Resolve(cfg, "other", env(map[string]string{"EMMA_CLIENT_SECRET": "env-secret"}))
	if s.ClientID != "o-id" || s.ClientSecret != "env-secret" || s.APIURL != "https://gw.example/external" || s.Context != "other" {
		t.Errorf("named context: %+v", s)
	}
}

// TestResolve_ContextFromEnv: $EMMA_CONTEXT picks a context over the current
// one; the flag wins over it.
func TestResolve_ContextFromEnv(t *testing.T) {
	cfg := &Config{CurrentContext: "a", Contexts: []Context{{Name: "a", ClientID: "1"}, {Name: "b", ClientID: "2"}, {Name: "c", ClientID: "3"}}}
	s, err := Resolve(cfg, "", env(map[string]string{EnvContext: "b"}))
	if err != nil || s.Context != "b" || s.ClientID != "2" {
		t.Errorf("env: %+v %v", s, err)
	}
	s, err = Resolve(cfg, "c", env(map[string]string{EnvContext: "b"}))
	if err != nil || s.Context != "c" {
		t.Errorf("flag over env: %+v %v", s, err)
	}
}

func TestResolve_NoContext(t *testing.T) {
	s, err := Resolve(&Config{}, "", env(map[string]string{"EMMA_CLIENT_ID": "id"}))
	if err != nil || s.Context != "" || s.ClientID != "id" {
		t.Errorf("env only: %+v %v", s, err)
	}
	if _, err := Resolve(&Config{}, "nope", env(nil)); !errors.Is(err, ErrNoContext) {
		t.Errorf("unknown context: %v", err)
	}
	cfg := &Config{CurrentContext: "gone"}
	if _, err := Resolve(cfg, "", env(nil)); !errors.Is(err, ErrNoContext) {
		t.Errorf("dangling current: %v", err)
	}
}

func TestResolve_BadGroup(t *testing.T) {
	cfg := &Config{CurrentContext: "a", Contexts: []Context{{Name: "a", ProjectGroup: "not-a-uuid"}}}
	if _, err := Resolve(cfg, "", env(nil)); err == nil || !strings.Contains(err.Error(), "project-group") {
		t.Errorf("file: %v", err)
	}
	if _, err := Resolve(&Config{}, "", env(map[string]string{"EMMA_PROJECT_GROUP_ID": uuid.Nil.String()})); err == nil {
		t.Error("nil group from env accepted")
	}
}
