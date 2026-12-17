package lookup

// Copied from emma-cli-v3 internal/lookup/connectors_test.go (origin/main 873f642).
// Unchanged.

import (
	"context"
	"testing"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

const providersBody = `{"providers":[
 {"providerCode":"AWS","connectorNames":["aws"]},
 {"providerCode":"DO","connectorNames":["digitalocean"]},
 {"providerCode":"EMMA","connectorNames":["cloudstack"]},
 {"providerCode":"TWO","connectorNames":["a","b"]}]}`

func TestConnector(t *testing.T) {
	c, gw := client(t)
	gw.On("GET", "{scope}/orderable-providers", testutil.Reply(200, providersBody))
	for provider, want := range map[string]string{"DO": "digitalocean", "emma": "cloudstack", "AWS": "aws", "TWO": "", "NOPE": ""} {
		if got := Connector(context.Background(), c, provider); got != want {
			t.Errorf("Connector(%s) = %q, want %q", provider, got, want)
		}
	}
}

// TestConnector_ReadFails answers "" so the template falls back to the
// lower-cased code; the calls after it say what is wrong.
func TestConnector_ReadFails(t *testing.T) {
	c, gw := client(t)
	gw.On("GET", "{scope}/orderable-providers", testutil.Reply(503, `{"code":"DOWN","message":"down"}`))
	if got := Connector(context.Background(), c, "DO"); got != "" {
		t.Errorf("got %q", got)
	}
}
