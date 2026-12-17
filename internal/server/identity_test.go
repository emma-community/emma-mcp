package server

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// TestServerInfo: every server, stdio (service app and
// signed-in user) and serve, names itself ms.emma/mcp with title emma,
// both in server/discover (its _meta serverInfo) and in a legacy
// initialize.
func TestServerInfo(t *testing.T) {
	g := testutil.NewGateway(t)
	servers := map[string]func() *mcp.Server{
		"stdio service app": func() *mcp.Server { return New(serviceApp(g, testutil.ClientSecret), Options{}) },
		"stdio user":        func() *mcp.Server { return NewLocal(&localDir{}, Options{}) },
		"serve":             func() *mcp.Server { return NewRemote(&localDir{}, Options{}) },
	}
	check := func(t *testing.T, how string, info *mcp.Implementation) {
		t.Helper()
		if info == nil || info.Name != "ms.emma/mcp" || info.Title != "emma" {
			t.Errorf("%s: serverInfo %+v, want name ms.emma/mcp, title emma", how, info)
		}
	}
	for name, srv := range servers {
		t.Run(name, func(t *testing.T) {
			// The SDK's client opens with server/discover.
			cs := connect(t, srv())
			check(t, "connect", cs.InitializeResult().ServerInfo)
			res, err := cs.Discover(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(res.Meta[mcp.MetaKeyServerInfo])
			if err != nil {
				t.Fatal(err)
			}
			var info *mcp.Implementation
			if err := json.Unmarshal(raw, &info); err != nil {
				t.Fatal(err)
			}
			check(t, "server/discover", info)

			// A client on an older revision sends initialize.
			st, ct := mcp.NewInMemoryTransports()
			ss, err := srv().Connect(t.Context(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ss.Close() })
			old, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).
				Connect(t.Context(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = old.Close() })
			if v := old.InitializeResult().ProtocolVersion; v != "2025-11-25" {
				t.Errorf("initialize negotiated %s, want 2025-11-25", v)
			}
			check(t, "initialize", old.InitializeResult().ServerInfo)
		})
	}
}
