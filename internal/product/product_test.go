package product

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/lookup"
	"github.com/emma-community/emma-mcp/internal/planfile"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// The tools' tests (internal/server) drive this package through an MCP
// client; these cover what the recorded answers do not reach.

func client(t *testing.T) *emma.Client {
	t.Helper()
	g := testutil.NewGateway(t)
	g.Catalog()
	c, err := emma.New(context.Background(), emma.WithBaseURL(g.BaseURL()), emma.WithCredentials(testutil.ClientID, testutil.ClientSecret),
		emma.WithHTTPClient(g.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestFillAccount: an open providerAccountId of the machine's line is
// filled with the connector's one account, or names its candidates.
func TestFillAccount(t *testing.T) {
	var vm emma.ProductDetail
	if err := json.Unmarshal(testutil.Fixture("product-vm.json"), &vm); err != nil {
		t.Fatal(err)
	}
	c := client(t)
	for provider, want := range map[string]string{
		"AWS":   testutil.Accounts["aws"][0],
		"GCP":   "<required: string, one of " + testutil.Accounts["gcp"][0] + "|" + testutil.Accounts["gcp"][1] + ">",
		"OVH":   "<required: string>",
		"OTHER": "<required: string>", // no such connector
	} {
		f := planfile.Template(planfile.TemplateInput{Product: &vm, Name: "w", ID: uuid.New(),
			Location: &emma.Location{ProviderCode: provider, Code: "x", Id: uuid.New()}})
		if err := fillAccount(context.Background(), c, f); err != nil {
			t.Fatal(err)
		}
		for _, at := range f.Products[0].Attributes {
			if at.Key == "providerAccountId" && at.Value != want {
				t.Errorf("%s: %v, want %s", provider, at.Value, want)
			}
		}
	}
	// Unplaced, there is no connector to look up.
	f := planfile.Template(planfile.TemplateInput{Product: &vm, Name: "w", ID: uuid.New()})
	if err := fillAccount(context.Background(), c, f); err != nil {
		t.Fatal(err)
	}
}

func TestPickTemplate(t *testing.T) {
	if PickTemplate(nil) != nil {
		t.Error("a template from none")
	}
	tpls := []emma.Template{{TemplateId: 1, DriverProfile: "DL-BASE"}, {TemplateId: 2, DriverProfile: "DL-PYTORCH"}}
	if got := PickTemplate(tpls); got.TemplateId != 1 {
		t.Errorf("no NONE: %d", got.TemplateId)
	}
	tpls = append(tpls, emma.Template{TemplateId: 3, DriverProfile: "NONE"})
	if got := PickTemplate(tpls); got.TemplateId != 3 {
		t.Errorf("NONE: %d", got.TemplateId)
	}
}

func TestShapeAttributes(t *testing.T) {
	var vm emma.ProductDetail
	if err := json.Unmarshal(testutil.Fixture("product-vm.json"), &vm); err != nil {
		t.Fatal(err)
	}
	if got := ShapeAttributes(&vm); len(got) != 2 || got[0] != "cpuCount" || got[1] != "ramSizeMb" {
		t.Errorf("sizes %v", got)
	}
	// Without numeric sizes, the price-defining attributes.
	for i := range vm.Attributes {
		vm.Attributes[i].ValueType = "string"
	}
	if got := ShapeAttributes(&vm); len(got) != 8 || got[0] != "connectorName" {
		t.Errorf("priced %v", got)
	}
}

func TestCheapest_PerPlace(t *testing.T) {
	for _, n := range []int{0, 11} {
		if _, _, err := Cheapest(context.Background(), nil, "virtual-machine", n); err == nil {
			t.Errorf("perPlace %d accepted", n)
		}
	}
}

// TestFillAccount_Connector: a DO template names DO's connector,
// digitalocean, as the platform reports it, and so finds the account the
// project orders DO through; the lower-cased code, do, names no connector.
func TestFillAccount_Connector(t *testing.T) {
	var vm emma.ProductDetail
	if err := json.Unmarshal(testutil.Fixture("product-vm.json"), &vm); err != nil {
		t.Fatal(err)
	}
	c := client(t)
	loc := &emma.Location{ProviderCode: "DO", Code: "ams3", Id: uuid.New()}
	for conn, want := range map[string]string{
		lookup.Connector(context.Background(), c, "DO"): testutil.Accounts["digitalocean"][0],
		"": "<required: string>",
	} {
		f := planfile.Template(planfile.TemplateInput{Product: &vm, Name: "w", ID: uuid.New(), Location: loc, Connector: conn})
		if err := fillAccount(context.Background(), c, f); err != nil {
			t.Fatal(err)
		}
		for _, at := range f.Products[0].Attributes {
			if at.Key == lookup.AttrProviderAccount && at.Value != want {
				t.Errorf("connector %q: providerAccountId %v, want %s", conn, at.Value, want)
			}
		}
	}
}
