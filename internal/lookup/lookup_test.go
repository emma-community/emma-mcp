package lookup

// Copied from emma-cli-v3 internal/lookup/lookup_test.go (origin/main ec5c3bd);
// adapted to this repository's fake gateway (Catalog, BaseURL).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

func client(t *testing.T) (*emma.Client, *testutil.Gateway) {
	t.Helper()
	gw := testutil.NewGateway(t)
	gw.Catalog()
	c, err := emma.New(context.Background(), emma.WithBaseURL(gw.BaseURL()), emma.WithCredentials(testutil.ClientID, testutil.ClientSecret))
	if err != nil {
		t.Fatal(err)
	}
	return c, gw
}

func TestProviderAccounts(t *testing.T) {
	c, _ := client(t)
	got, err := ProviderAccounts(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, a := range got {
		s = append(s, fmt.Sprintf("%s/%s %v %q %d %v", a.ProviderCode, a.ConnectorName, a.AccountRequired, a.ProviderAccountID,
			len(a.ProviderAccountIDs), a.ProviderAccountIDs != nil))
	}
	want := `AWS/aws true "00000000-0000-4000-8000-000000000701" 1 true|AZURE/azure true "00000000-0000-4000-8000-000000000702" 1 true|` +
		`GCP/gcp true "" 2 true|MEGAPORT/megaport false "" 0 true|OVH/ovh true "" 0 true|` +
		`DO/digitalocean true "00000000-0000-4000-8000-0000000007a5" 1 true|EMMA/cloudstack false "" 0 true|` +
		`TWO/two-a false "" 0 true|TWO/two-b false "" 0 true`
	if strings.Join(s, "|") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(s, "|"), want)
	}
}

// TestProviderAccounts_NoneNeeded gives a connector that needs no account
// none, whatever the resolution derived for its probe line.
func TestProviderAccounts_NoneNeeded(t *testing.T) {
	c, gw := client(t)
	gw.On("POST", "{scope}/configuration-resolutions", testutil.AccountResolution(map[string][]string{"megaport": {"acc-m"}}))
	got, err := ProviderAccounts(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range got {
		if a.ConnectorName == "megaport" && (a.ProviderAccountID != "" || len(a.ProviderAccountIDs) != 0) {
			t.Errorf("megaport: %+v", a)
		}
	}
}

func TestProviderAccounts_Refused(t *testing.T) {
	c, gw := client(t)
	gw.On("GET", "{scope}/orderable-providers", testutil.Reply(403, `{"code":"FORBIDDEN","message":"no"}`))
	if _, err := ProviderAccounts(context.Background(), c); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("err %v", err)
	}
}

func variant(p, loc string, amount float64) Variant {
	return Variant{ProviderCode: p, LocationCode: loc, MonthlyAmount: amount}
}

func machine(p, loc, typ string, amount float64) Variant {
	v := variant(p, loc, amount)
	v.ProviderComputeType = typ
	return v
}

// TestMerge keeps one variant per place, the cheapest, cheapest first, the
// earlier list and the earlier row winning ties.
func TestMerge(t *testing.T) {
	shared := []Variant{variant("H", "hel1", 5.49), variant("A", "ap", 5.49), variant("G", "eu", 11)}
	standard := []Variant{variant("G", "eu", 10), variant("X", "x", 5.49), variant("H", "hel1", 40)}
	var got []string
	for _, v := range Merge(1, shared, standard) {
		got = append(got, fmt.Sprintf("%s/%s %v", v.ProviderCode, v.LocationCode, v.MonthlyAmount))
	}
	if want := "H/hel1 5.49|A/ap 5.49|X/x 5.49|G/eu 10"; strings.Join(got, "|") != want {
		t.Errorf("got %s, want %s", strings.Join(got, "|"), want)
	}
	if len(Merge(1)) != 0 {
		t.Error("empty")
	}
}

// TestMerge_PerPlace keeps up to n machines per place, cheapest first, a
// machine once.
func TestMerge_PerPlace(t *testing.T) {
	shared := []Variant{machine("H", "hel1", "cx23", 5), machine("H", "hel1", "cx33", 8), machine("G", "eu", "e2", 9),
		machine("H", "hel1", "cx43", 15)}
	standard := []Variant{machine("H", "hel1", "ccx13", 7), machine("G", "eu", "e2", 9), machine("G", "eu", "n2", 12)}
	var got []string
	for _, v := range Merge(2, shared, standard) {
		got = append(got, fmt.Sprintf("%s/%s %s %v", v.ProviderCode, v.LocationCode, v.ProviderComputeType, v.MonthlyAmount))
	}
	if want := "H/hel1 cx23 5|H/hel1 ccx13 7|G/eu e2 9|G/eu n2 12"; strings.Join(got, "|") != want {
		t.Errorf("got %s, want %s", strings.Join(got, "|"), want)
	}
}

// TestVariants reads the root line's values of each variant.
func TestVariants(t *testing.T) {
	root, vol := uuid.New(), uuid.New()
	var p emma.Price
	err := json.Unmarshal([]byte(`{"currency":"EUR","keysConsidered":2,"lines":[],"variants":[
	  {"variantId":"HETZNER:hetzner-hel1","providerCode":"HETZNER","locationCode":"hetzner-hel1","totalMonthlyAmount":5.49,
	   "answeredAttributes":[],"divergences":[],"chosenConfiguration":[
	    {"ephemeralId":"`+root.String()+`","attributeKey":"dataCenterName","value":"hel1"},
	    {"ephemeralId":"`+vol.String()+`","attributeKey":"dataCenterName","value":"other"},
	    {"ephemeralId":"`+root.String()+`","attributeKey":"providerComputeType","value":"cx23"},
	    {"ephemeralId":"`+root.String()+`","attributeKey":"cpuType","value":"SHARED"},
	    {"ephemeralId":"`+root.String()+`","attributeKey":"cpuCount","value":2},
	    {"ephemeralId":"`+root.String()+`","attributeKey":"ramSizeMb","value":"4096"}]},
	  {"variantId":"X:x","providerCode":"X","locationCode":"x","answeredAttributes":[],"divergences":[],"chosenConfiguration":[]}]}`), &p)
	if err != nil {
		t.Fatal(err)
	}
	got := Variants(&p, root, "STANDARD")
	if len(got) != 2 {
		t.Fatalf("%d variants", len(got))
	}
	v := got[0]
	if v.DataCenterName != "hel1" || v.ProviderComputeType != "cx23" || v.CPUType != "SHARED" || v.CPUCount != "2" || v.RAMSizeMb != "4096" ||
		v.MonthlyAmount != 5.49 || v.Currency != "EUR" {
		t.Errorf("%+v", v)
	}
	if got[1].CPUType != "STANDARD" || got[1].MonthlyAmount != 0 {
		t.Errorf("%+v", got[1])
	}
}

// TestQuoteRequest sets the CPU type on the root line only, and the
// candidates only when bounded.
func TestQuoteRequest(t *testing.T) {
	root, vol := uuid.New(), uuid.New()
	attrs := []broker.ProductAttributeValue{{AttributeKey: AttrCPUType, Value: "STANDARD"}, {AttributeKey: AttrCPUCount, Value: 1}}
	q := Quote{Root: root, Lines: []emma.PriceLine{{EphemeralId: root, Attributes: &attrs}, {EphemeralId: vol}}}
	req := q.request("")
	if req.Candidates != nil || len(*req.Products[0].Attributes) != 2 || (*req.Products[0].Attributes)[0].Value != "STANDARD" {
		t.Errorf("as is: %+v", req)
	}
	q.LocationCodes = []string{"hel1"}
	req = q.request("SHARED")
	a := *req.Products[0].Attributes
	if len(a) != 2 || a[0].AttributeKey != AttrCPUCount || a[1].Value != "SHARED" || req.Products[1].Attributes != nil {
		t.Errorf("shared: %+v", req.Products)
	}
	if req.Candidates == nil || req.Candidates.ProviderCodes != nil || (*req.Candidates.LocationCodes)[0] != "hel1" {
		t.Errorf("candidates %+v", req.Candidates)
	}
	if attrs[0].Value != "STANDARD" {
		t.Error("the quote's lines changed")
	}
	q.PerPlace = 1
	if req = q.request(""); req.Candidates.PerPlace != nil {
		t.Errorf("perPlace 1 sent: %+v", req.Candidates)
	}
	q.LocationCodes, q.PerPlace = nil, 3
	if req = q.request(""); req.Candidates == nil || req.Candidates.PerPlace == nil || *req.Candidates.PerPlace != 3 ||
		req.Candidates.LocationCodes != nil {
		t.Errorf("perPlace 3: %+v", req.Candidates)
	}
	q = Quote{Root: root, Lines: []emma.PriceLine{{EphemeralId: root}}}
	if a := *q.request("HPC").Products[0].Attributes; len(a) != 1 || a[0].Value != "HPC" {
		t.Errorf("no attributes: %+v", a)
	}
}

// TestCheapest prices once per CPU type and merges; one refusal fails it.
func TestCheapest(t *testing.T) {
	c, gw := client(t)
	root, vol := uuid.New(), uuid.New()
	parent := []broker.PriceRequestParent{{ParentEphemeralId: &root}}
	q := Quote{Root: root, Lines: []emma.PriceLine{{EphemeralId: root, ProductKey: "virtual-machine"},
		{EphemeralId: vol, ProductKey: "volume", Parents: &parent}}}
	got, err := Cheapest(context.Background(), c, q)
	if err != nil || len(got) != 4 || got[0].ProviderComputeType != "t3.small" || got[0].CPUType != "" {
		t.Errorf("one request: %+v %v", got, err)
	}
	q.CPUTypes = []string{"SHARED", "STANDARD", "HPC"}
	got, err = Cheapest(context.Background(), c, q)
	if err != nil || len(got) != 4 || got[2].ProviderComputeType != "n2-standard-2" || got[2].CPUType != "STANDARD" {
		t.Errorf("per CPU type: %+v %v", got, err)
	}
	q.PerPlace = 2
	got, err = Cheapest(context.Background(), c, q)
	var rows []string
	for _, v := range got {
		rows = append(rows, fmt.Sprintf("%s %s %v", v.LocationCode, v.ProviderComputeType, v.MonthlyAmount))
	}
	want := "aws-af-south-1 t3.small 5.49|aws-eu-west-3 t3.micro 5.49|aws-eu-west-3 t3.small 7.1|aws-af-south-1 t3.medium 9.12|" +
		"gcp-europe-west1 n2-standard-2 10.24|gcp-europe-west1 e2-small 11.49|azure-westeurope B1ms 19.49|azure-westeurope B2s 34.1"
	if err != nil || strings.Join(rows, "|") != want {
		t.Errorf("per place 2: %v\n got %s\nwant %s", err, strings.Join(rows, "|"), want)
	}
	gw.On("POST", "{scope}/prices", testutil.Reply(400, `{"code":"BAD_REQUEST","message":"refused"}`))
	if _, err := Cheapest(context.Background(), c, q); err == nil {
		t.Error("a refusal passed")
	}
}
