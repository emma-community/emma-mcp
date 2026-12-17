package remote

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/discovery"
)

// servedVersions returns the protocol versions of the SDK at which a client
// completes the handshake with the real handler and then lists the tools,
// newest first. The 2026-07-28 client uses server/discover; older ones
// initialize.
func servedVersions(t *testing.T, st *stand, token string) []string {
	t.Helper()
	var served []string
	for _, v := range mcp.SupportedProtocolVersions() {
		tr := &mcp.StreamableClientTransport{Endpoint: st.resource, HTTPClient: &http.Client{Transport: bearer{token}}}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).
			Connect(t.Context(), tr, &mcp.ClientSessionOptions{ProtocolVersion: v})
		if err != nil {
			t.Logf("%s: handshake: %v", v, err)
			continue
		}
		got := cs.InitializeResult().ProtocolVersion
		_, lerr := cs.ListTools(t.Context(), nil)
		_ = cs.Close()
		if got != v || lerr != nil {
			t.Logf("%s: negotiated %s, tools/list: %v", v, got, lerr)
			continue
		}
		served = append(served, v)
	}
	return served
}

// rpc posts one JSON-RPC message as a client that sends no
// MCP-Protocol-Version header, as a 2025-03-26 client does, and returns the
// status and body.
func rpc(t *testing.T, st *stand, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, st.resource, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The Server Card lists exactly the protocol versions the stateless handler
// serves. Every SDK version completes the handshake through the SDK client,
// but 2024-11-05 predates Streamable HTTP: its clients speak HTTP+SSE and
// open a GET event stream first, which the stateless handler refuses with
// 405, so the card leaves it out.
func TestRemote_ProtocolVersions(t *testing.T) {
	st := newStand(t, false)
	token := st.token(t, "openid mcp:read")

	served := servedVersions(t, st, token)
	if !slices.Equal(served, mcp.SupportedProtocolVersions()) {
		t.Fatalf("served %v, want every SDK version %v", served, mcp.SupportedProtocolVersions())
	}

	// A 2025-03-26 client sends no version header: initialize, then a request.
	status, body := rpc(t, st, token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"raw","version":"0"}}}`)
	if status != http.StatusOK || !strings.Contains(body, `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("initialize at 2025-03-26: %d %s", status, body)
	}
	status, body = rpc(t, st, token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if status != http.StatusOK || !strings.Contains(body, `"emma_cheapest"`) {
		t.Fatalf("tools/list without a version header: %d %s", status, body)
	}

	// The HTTP+SSE transport of 2024-11-05 starts with GET on the endpoint.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, st.resource, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET event stream: %d, want 405", resp.StatusCode)
	}

	want := slices.DeleteFunc(served, func(v string) bool { return v == "2024-11-05" })
	d, err := discovery.New("v0.1.0", st.resource)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Card().Remotes[0].SupportedProtocolVersions; !slices.Equal(got, want) {
		t.Errorf("card lists %v, the handler serves %v over Streamable HTTP", got, want)
	}
}
