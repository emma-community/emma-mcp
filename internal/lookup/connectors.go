package lookup

// Copied from emma-cli-v3 internal/lookup/connectors.go (origin/main 873f642).
// Unchanged.

import (
	"context"
	"strings"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Connector is the connectorName the client's project orders provider
// through, as the catalogue spells it: the code lower-cased for most, but
// DO orders through digitalocean and EMMA through cloudstack. It reads the
// project's orderable providers (one GET, saves nothing) and answers "" when
// that read fails or names no connector, or several, for provider; the
// caller then falls back to the lower-cased code.
//
// SDK: should become a hand-written Client.OrderableProviders; until then
// this is the generated call, best effort.
func Connector(ctx context.Context, c *emma.Client, provider string) string {
	conn := ""
	_ = c.InScope(ctx, func(s emma.Scope) error {
		r, err := c.Gen().Broker().ListOrderableProvidersAtProjectWithResponse(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, nil)
		if err != nil || r.JSON200 == nil {
			return err
		}
		for _, p := range r.JSON200.Providers {
			if strings.EqualFold(p.ProviderCode, provider) && len(p.ConnectorNames) == 1 {
				conn = p.ConnectorNames[0]
			}
		}
		return nil
	})
	return conn
}
