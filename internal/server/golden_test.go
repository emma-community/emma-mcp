package server

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// The goldens in testdata/golden are what the service-app server (stdio)
// and the remote server (serve) listed before local mode existed (main at
// 4c6b4f4): local mode must not change either (AC4).

// listing is what a client sees of a server: its instructions and tools.
type listing struct {
	Instructions string            `json:"instructions"`
	Tools        []json.RawMessage `json:"tools"`
}

func golden(t *testing.T, name string) listing {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json")) //nolint:gosec // a testdata file
	if err != nil {
		t.Fatal(err)
	}
	var l listing
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

// live is the listing of srv, encoded as the goldens are.
func live(t *testing.T, srv *mcp.Server) []byte {
	t.Helper()
	cs := connect(t, srv)
	b, err := json.MarshalIndent(map[string]any{
		"instructions": cs.InitializeResult().Instructions,
		"tools":        listTools(t, cs),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestGolden_ServiceAndServe(t *testing.T) {
	g := testutil.NewGateway(t)
	users := auth.NewUsers(auth.NewExchanger("http://127.0.0.1:1/token", "a", "b", nil), config.Settings{}, nil)
	for name, srv := range map[string]*mcp.Server{
		"service":          New(serviceApp(g, testutil.ClientSecret), Options{}),
		"service-readonly": New(serviceApp(g, testutil.ClientSecret), Options{ReadOnly: true}),
		"serve":            NewRemote(users, Options{}),
		"serve-readonly":   NewRemote(users, Options{ReadOnly: true}),
	} {
		want, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json")) //nolint:gosec // a testdata file
		if err != nil {
			t.Fatal(err)
		}
		if got := live(t, srv); !bytes.Equal(got, want) {
			t.Errorf("%s: the listing differs from testdata/golden/%s.json", name, name)
		}
	}
}
