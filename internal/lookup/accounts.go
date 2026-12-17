// Package lookup answers the questions a plan file leaves open that the
// platform has no direct read for yet: which provider account a project
// orders through, which connector it orders a provider through, and which
// machines at which places are the cheapest. The account lookup is the
// SDK's (Client.ProviderAccounts); this package keeps the CLI's view of it,
// the connector lookup and the price lookup, a few documented broker calls
// meant to move into the SDK too.
//
// Copied from emma-cli-v3 internal/lookup (origin/main 873f642), accounts.go,
// connectors.go and price.go unchanged (the CLI's logic is copied, not
// shared).
package lookup

import (
	"context"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Attribute keys the lookups read and write.
const (
	AttrConnector       = "connectorName"
	AttrProviderAccount = "providerAccountId"
)

// ProviderAccount is the provider account (or the candidates) a project
// orders through one connector, as `emma provider accounts -o json` lists
// it.
type ProviderAccount struct {
	ProviderCode  string `json:"providerCode"`
	ConnectorName string `json:"connectorName"`
	// AccountRequired is false where the connector orders without a
	// provider account; it then has no account.
	AccountRequired bool `json:"accountRequired"`
	// ProviderAccountID is the account the platform derived: the group's
	// only connected account for the connector. Empty when there are
	// several (ProviderAccountIDs lists them) or none.
	ProviderAccountID string `json:"providerAccountId,omitempty"`
	// ProviderAccountIDs are the accounts an order may name: the derived
	// one, or every candidate when there are several; never null.
	ProviderAccountIDs []string `json:"providerAccountIds"`
}

// ProviderAccounts lists, per connector the client's project orders
// through, the provider account an order there uses: the SDK's
// Client.ProviderAccounts (the orderable providers, then one configuration
// resolution; saves nothing), in the CLI's shape. Needs MANAGE.
func ProviderAccounts(ctx context.Context, c *emma.Client) ([]ProviderAccount, error) {
	accounts, err := c.ProviderAccounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderAccount, 0, len(accounts))
	for _, a := range accounts {
		row := ProviderAccount{ProviderCode: a.ProviderCode, ConnectorName: a.ConnectorName, AccountRequired: a.AccountRequired,
			ProviderAccountIDs: []string{}}
		// A connector that needs no account orders with none, whatever the
		// resolution says of its probe line.
		if a.AccountRequired {
			row.ProviderAccountID = a.ProviderAccountID
			row.ProviderAccountIDs = append(row.ProviderAccountIDs, a.PermittedAccountIDs...)
		}
		out = append(out, row)
	}
	return out, nil
}
