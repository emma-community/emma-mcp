package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestVersion(t *testing.T) {
	var out, errOut strings.Builder
	a := &App{Stdout: &out, Stderr: &errOut, Getenv: env(nil)}
	if code := a.Run(t.Context(), []string{"version"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	// Test binaries record dependency versions (Go 1.27 and later, which
	// go.mod requires), so the SDK line carries a real version.
	for _, want := range []string{"emma-mcp\t", "emma-go-sdk-v3\tv", "go\t"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q lacks %q", out.String(), want)
		}
	}
}

func TestRun_Errors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("contexts: [:"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown command", []string{"bogus"}, "unknown command"},
		{"unknown context", []string{"stdio", "--config", filepath.Join(dir, "none.yaml"), "--context", "nope"}, "no such context"},
		{"bad config", []string{"stdio", "--config", bad}, "parsing config"},
		{"stray argument", []string{"stdio", "x"}, "unknown command"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var errOut strings.Builder
			a := &App{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &errOut, Getenv: env(nil)}
			if code := a.Run(t.Context(), tt.args); code != 1 || !strings.Contains(errOut.String(), tt.want) {
				t.Errorf("exit %d, stderr %q; want 1 and %q", code, errOut.String(), tt.want)
			}
		})
	}
}

// TestStdio: the stdio command speaks MCP over its streams, as the service
// app of the environment; it ends cleanly when stdin closes.
func TestStdio(t *testing.T) {
	g := testutil.NewGateway(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	a := &App{Stdin: inR, Stdout: outW, Stderr: io.Discard, HTTPClient: g.Client(), Getenv: env(map[string]string{
		"EMMA_CONFIG": filepath.Join(t.TempDir(), "none.yaml"), "EMMA_API_URL": g.BaseURL(),
		"EMMA_CLIENT_ID": testutil.ClientID, "EMMA_CLIENT_SECRET": testutil.ClientSecret,
	})}
	done := make(chan int, 1)
	go func() { done <- a.Run(context.Background(), []string{"stdio", "--read-only"}) }()

	lines := bufio.NewScanner(outR)
	send := func(msg string) map[string]any {
		t.Helper()
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
		if !lines.Scan() {
			t.Fatalf("no answer to %s: %v", msg, lines.Err())
		}
		var resp map[string]any
		if err := json.Unmarshal(lines.Bytes(), &resp); err != nil {
			t.Fatalf("answer %s: %v", lines.Bytes(), err)
		}
		return resp
	}
	init := send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if info, _ := init["result"].(map[string]any)["serverInfo"].(map[string]any); info["name"] != "ms.emma/mcp" || info["title"] != "emma" {
		t.Errorf("initialize: %v", init)
	}
	if _, err := io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	call := send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"emma_whoami","arguments":{}}}`)
	sc, _ := call["result"].(map[string]any)["structuredContent"].(map[string]any)
	if sc["projectId"] != g.Project.String() {
		t.Errorf("tools/call: %v", call)
	}

	_ = inW.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stdio did not end when stdin closed")
	}
}

func TestServe(t *testing.T) {
	iss := testutil.NewIssuer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	addrs := make(chan net.Addr, 1)
	var errOut syncBuffer
	a := &App{Stdout: io.Discard, Stderr: &errOut, Ready: func(ad net.Addr) { addrs <- ad },
		Getenv: env(map[string]string{
			EnvIssuerURL: iss.URL(), EnvExchangeClientSecret: "s", EnvListen: "127.0.0.1:0", "EMMA_API_URL": "http://127.0.0.1:1/external",
		})}
	code := make(chan int, 1)
	go func() {
		code <- a.Run(ctx, []string{"serve", "--resource-url", "http://emma-mcp.example/mcp", "--read-only"})
	}()
	var addr net.Addr
	select {
	case addr = <-addrs:
	case c := <-code:
		t.Fatalf("exit %d: %s", c, errOut.String())
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr.String()+"/healthz", http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("healthz %d", resp.StatusCode)
	}
	cancel()
	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("exit %d: %s", c, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no shutdown")
	}
	logs := errOut.String()
	for _, want := range []string{`"msg":"listening"`, `"readOnly":true`, `"msg":"shutting down"`, `"path":"/healthz"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s: %s", want, logs)
		}
	}
}

func TestServe_Errors(t *testing.T) {
	iss := testutil.NewIssuer(t)
	for _, tt := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no URLs", nil, nil, "--resource-url and --issuer-url"},
		{"no secret", map[string]string{EnvResourceURL: "https://x/mcp", EnvIssuerURL: iss.URL()}, nil, EnvExchangeClientSecret},
		{"bad issuer", map[string]string{EnvExchangeClientSecret: "s"}, []string{"--resource-url", "https://x/mcp", "--issuer-url", "http://127.0.0.1:1/realms/emma"}, "discovering the issuer"},
		{"bad listen", map[string]string{EnvExchangeClientSecret: "s", EnvIssuerURL: iss.URL(), EnvResourceURL: "https://x/mcp"}, []string{"--listen", "256.0.0.1:x"}, "listen"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var errOut strings.Builder
			a := &App{Stdout: io.Discard, Stderr: &errOut, Getenv: env(tt.env)}
			if code := a.Run(t.Context(), append([]string{"serve"}, tt.args...)); code != 1 || !strings.Contains(errOut.String(), tt.want) {
				t.Errorf("exit %d, stderr %q; want 1 and %q", code, errOut.String(), tt.want)
			}
		})
	}
}

// syncBuffer is a buffer the server's goroutines write to.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
