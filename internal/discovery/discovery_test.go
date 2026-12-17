package discovery

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

const testURL = "https://mcp.emma.ms/mcp"

func mustNew(t *testing.T, version, resourceURL string) *Documents {
	t.Helper()
	d, err := New(version, resourceURL)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// asMap decodes b, a JSON object.
func asMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCard(t *testing.T) {
	d := mustNew(t, "v0.1.0", testURL)
	want := `{
  "$schema": "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json",
  "name": "ms.emma/mcp",
  "title": "emma",
  "version": "v0.1.0",
  "description": "Plan, price and order VMs across clouds through your emma account.",
  "websiteUrl": "https://docs.emma.ms/",
  "remotes": [
    {
      "type": "streamable-http",
      "url": "https://mcp.emma.ms/mcp",
      "supportedProtocolVersions": [
        "2026-07-28",
        "2025-11-25",
        "2025-06-18",
        "2025-03-26"
      ]
    }
  ]
}
`
	if got := string(d.CardJSON()); got != want {
		t.Errorf("card:\n%s\nwant:\n%s", got, want)
	}
	c := d.Card()
	if c.Name != "ms.emma/mcp" || c.Version != "v0.1.0" || c.Remotes[0].URL != testURL {
		t.Errorf("Card() = %+v", c)
	}
}

func TestServerJSON(t *testing.T) {
	d := mustNew(t, "v0.1.0", testURL)
	want := `{
  "$schema": "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",
  "name": "ms.emma/mcp",
  "title": "emma",
  "version": "v0.1.0",
  "description": "Plan, price and order VMs across clouds through your emma account.",
  "websiteUrl": "https://docs.emma.ms/",
  "remotes": [
    {
      "type": "streamable-http",
      "url": "https://mcp.emma.ms/mcp"
    }
  ]
}
`
	if got := string(d.ServerJSON()); got != want {
		t.Errorf("server.json:\n%s\nwant:\n%s", got, want)
	}
}

// The card and server.json agree on every shared field, the URL included.
func TestCardAndServerJSONAgree(t *testing.T) {
	d := mustNew(t, "v1.2.3", "http://localhost:8080/mcp")
	card, srv := asMap(t, d.CardJSON()), asMap(t, d.ServerJSON())
	for _, k := range []string{"name", "title", "version", "description", "websiteUrl"} {
		if card[k] != srv[k] {
			t.Errorf("%s: card %v, server.json %v", k, card[k], srv[k])
		}
	}
	cr := card["remotes"].([]any)[0].(map[string]any)
	sr := srv["remotes"].([]any)[0].(map[string]any)
	if cr["url"] != sr["url"] || cr["url"] != "http://localhost:8080/mcp" || cr["type"] != sr["type"] {
		t.Errorf("remotes: card %v, server.json %v", cr, sr)
	}
	if card["version"] != "v1.2.3" {
		t.Errorf("version %v", card["version"])
	}
	if _, ok := sr["supportedProtocolVersions"]; ok {
		t.Error("server.json lists protocol versions")
	}
}

func TestNew_DevelBuildRefused(t *testing.T) {
	for _, v := range []string{"", "(devel)"} {
		if d, err := New(v, testURL); !errors.Is(err, ErrDevelBuild) || d != nil {
			t.Errorf("New(%q) = %v, %v; want ErrDevelBuild", v, d, err)
		}
	}
}

func TestNew_ResourceURL(t *testing.T) {
	ok := []string{
		"https://mcp.emma.ms/mcp", "https://mcp.emma.ms", "https://mcp.emma.ms:8443/mcp",
		"http://localhost:8080/mcp", "http://127.0.0.1/mcp", "http://[::1]:8080/mcp",
	}
	for _, u := range ok {
		if _, err := New("v0.1.0", u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{
		"", "mcp.emma.ms/mcp", "/mcp", "ftp://mcp.emma.ms/mcp", "http://mcp.emma.ms/mcp", "http://10.0.0.1/mcp",
		"https://mcp.emma.ms/mcp?x=1", "https://mcp.emma.ms/mcp?", "https://mcp.emma.ms/mcp#f",
		"https://user:pw@mcp.emma.ms/mcp", "https://mcp.emma.ms/a b", "https://%zz", "https:opaque",
	}
	for _, u := range bad {
		if _, err := New("v0.1.0", u); err == nil || errors.Is(err, ErrDevelBuild) {
			t.Errorf("%q: err %v, want a URL error", u, err)
		}
	}
}

// The copies a caller gets do not change the documents.
func TestDocuments_Copies(t *testing.T) {
	d := mustNew(t, "v0.1.0", testURL)
	c := d.Card()
	c.Remotes[0].SupportedProtocolVersions[0] = "x"
	c.Remotes[0].URL = "x"
	b := d.CardJSON()
	b[0] = 'x'
	s := d.ServerJSON()
	s[0] = 'x'
	if d.Card().Remotes[0].URL != testURL || d.Card().Remotes[0].SupportedProtocolVersions[0] != "2026-07-28" ||
		d.CardJSON()[0] != '{' || d.ServerJSON()[0] != '{' {
		t.Error("a copy changed the documents")
	}
}

// The protocol versions are the SDK's, newest first, from the first one
// that defines Streamable HTTP.
func TestProtocolVersions(t *testing.T) {
	got := protocolVersions()
	if !slices.Equal(got, []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"}) {
		t.Errorf("protocolVersions() = %v", got)
	}
}

// schema reads a vendored upstream schema; ref, when set, validates
// against that definition.
func schema(t *testing.T, file, ref string) *jsonschema.Resolved {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", file)) //nolint:gosec // a vendored schema named by the test
	if err != nil {
		t.Fatal(err)
	}
	if ref != "" {
		m := asMap(t, b)
		m["$ref"] = ref
		if b, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// The generated documents validate against the upstream schemas: the
// card against ext-server-card@28db12c schema.json #/$defs/ServerCard,
// server.json against registry@cc1e617 2025-12-11.json. A document that
// breaks them is refused, so the check is live.
func TestSchemas(t *testing.T) {
	card := schema(t, "server-card.schema.json", "#/$defs/ServerCard")
	srv := schema(t, "server-2025-12-11.schema.json", "")
	for _, u := range []string{testURL, "http://localhost:8080/mcp"} {
		d := mustNew(t, "v0.1.0", u)
		if err := card.Validate(asMap(t, d.CardJSON())); err != nil {
			t.Errorf("card (%s): %v", u, err)
		}
		if err := srv.Validate(asMap(t, d.ServerJSON())); err != nil {
			t.Errorf("server.json (%s): %v", u, err)
		}
	}
	d := mustNew(t, "v0.1.0", testURL)
	for name, tc := range map[string]struct {
		rs   *jsonschema.Resolved
		doc  []byte
		edit func(map[string]any)
	}{
		"card bad name":         {card, d.CardJSON(), func(m map[string]any) { m["name"] = "emma-mcp" }},
		"card long description": {card, d.CardJSON(), func(m map[string]any) { m["description"] = strings.Repeat("x", 101) }},
		"card wrong $schema":    {card, d.CardJSON(), func(m map[string]any) { m["$schema"] = ServerSchema }},
		"server.json bad name":  {srv, d.ServerJSON(), func(m map[string]any) { m["name"] = "emma-mcp" }},
		"server.json no remote url": {srv, d.ServerJSON(), func(m map[string]any) {
			delete(m["remotes"].([]any)[0].(map[string]any), "url")
		}},
	} {
		m := asMap(t, tc.doc)
		tc.edit(m)
		if err := tc.rs.Validate(m); err == nil {
			t.Errorf("%s: validated", name)
		}
	}
}
