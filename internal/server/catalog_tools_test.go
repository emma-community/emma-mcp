package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/planfile"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// catalogServer is a client of a server on a fake gateway with the
// catalogue routes.
func catalogServer(t *testing.T) (*mcp.ClientSession, *testutil.Gateway) {
	t.Helper()
	g := testutil.NewGateway(t)
	g.Catalog()
	return connect(t, New(serviceApp(g, testutil.ClientSecret), Options{})), g
}

// call calls tool with args and checks the result against the tool's
// outputSchema, error results included.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	conforms(t, cs, tool, res)
	return res
}

// ok calls tool, wants a success and decodes its structuredContent into v.
func ok(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, v any) string {
	t.Helper()
	res := call(t, cs, tool, args)
	if res.IsError {
		t.Fatalf("%s: error %s", tool, text(t, res))
	}
	decode(t, res.StructuredContent, v)
	line := text(t, res)
	if strings.Contains(line, "\n") {
		t.Errorf("%s: summary is not one line: %q", tool, line)
	}
	return line
}

// fails calls tool and wants an error result with code.
func fails(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, code, inMessage string) toolerr.Error {
	t.Helper()
	e := toolError(t, call(t, cs, tool, args))
	if e.Code != code || !strings.Contains(e.Message, inMessage) {
		t.Errorf("%s: error %+v, want %s with %q", tool, e, code, inMessage)
	}
	return e
}

var catalogTools = []string{"emma_products_list", "emma_product_get", "emma_product_template", "emma_compute_types",
	"emma_cheapest", "emma_provider_accounts"}

func TestListTools_Catalog(t *testing.T) {
	cs, g := catalogServer(t)
	tools := listTools(t, cs)
	var names []string
	byName := map[string]*mcp.Tool{}
	for _, tl := range tools {
		names = append(names, tl.Name)
		byName[tl.Name] = tl
	}
	want := append(append(append([]string{"emma_whoami", "emma_plan_check"}, catalogTools...), stateTools...), writeTools...)
	slices.Sort(want) // the SDK lists the tools by name
	if !slices.Equal(names, want) {
		t.Fatalf("tools %v, want %v", names, want)
	}
	type schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
		AnyOf      []struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"anyOf"`
	}
	inputs := map[string][]string{
		"emma_products_list": {"limit", "cursor"}, "emma_product_get": {"key", "shapes"},
		"emma_product_template": {"key", "use", "provider", "location", "name", "attributes"},
		"emma_compute_types":    {"key", "provider", "location"}, "emma_cheapest": {"key", "perPlace"},
		"emma_provider_accounts": {},
	}
	outputs := map[string][]string{
		"emma_products_list": {"items", "nextCursor"}, "emma_product_get": {"product", "schema", "shapes"},
		"emma_product_template": {"plan", "needs", "reused"}, "emma_compute_types": {"items", "total"},
		"emma_cheapest": {"items", "total"}, "emma_provider_accounts": {"items"},
	}
	for _, name := range catalogTools {
		tl := byName[name]
		a := tl.Annotations
		if a == nil || !a.ReadOnlyHint || !a.IdempotentHint || a.OpenWorldHint == nil || !*a.OpenWorldHint || a.DestructiveHint != nil {
			t.Errorf("%s: annotations %+v", name, a)
		}
		var in, out schema
		decode(t, tl.InputSchema, &in)
		decode(t, tl.OutputSchema, &out)
		for _, p := range inputs[name] {
			if _, ok := in.Properties[p]; !ok {
				t.Errorf("%s: input lacks %s", name, p)
			}
		}
		if len(in.Properties) != len(inputs[name]) {
			t.Errorf("%s: input properties %v", name, in.Properties)
		}
		if strings.HasSuffix(name, "_list") || name == "emma_provider_accounts" {
			if slices.Contains(in.Required, "key") {
				t.Errorf("%s: requires key", name)
			}
		} else if !slices.Contains(in.Required, "key") {
			t.Errorf("%s: key not required: %v", name, in.Required)
		}
		if out.Type != "object" || len(out.AnyOf) != 2 {
			t.Fatalf("%s: outputSchema %+v", name, out)
		}
		for _, p := range outputs[name] {
			if _, ok := out.AnyOf[0].Properties[p]; !ok {
				t.Errorf("%s: output lacks %s", name, p)
			}
		}
		if _, ok := out.AnyOf[1].Properties["hint"]; !ok {
			t.Errorf("%s: the second branch is not the error", name)
		}
		b, _ := json.Marshal(tl.OutputSchema)
		if strings.Contains(string(b), `"maxItems":16`) {
			t.Errorf("%s: a UUID is inferred as a byte array: %s", name, b)
		}
	}
	var limit struct {
		Properties map[string]struct {
			Minimum, Maximum, Default float64
		} `json:"properties"`
	}
	decode(t, byName["emma_products_list"].InputSchema, &limit)
	if l := limit.Properties["limit"]; l.Minimum != 1 || l.Maximum != 100 || l.Default != 20 {
		t.Errorf("limit %+v", l)
	}
	decode(t, byName["emma_cheapest"].InputSchema, &limit)
	if l := limit.Properties["perPlace"]; l.Minimum != 1 || l.Maximum != 10 || l.Default != 1 {
		t.Errorf("perPlace %+v", l)
	}
	if g.Issues.Load() != 0 {
		t.Error("listing the tools called the API")
	}
}

// TestProductsList_Pages: a cursor round trip reads every product once.
func TestProductsList_Pages(t *testing.T) {
	cs, g := catalogServer(t)
	var keys []string
	args := map[string]any{"limit": 10}
	pages := 0
	for {
		var out ProductList
		line := ok(t, cs, "emma_products_list", args, &out)
		pages++
		for _, p := range out.Items {
			keys = append(keys, p.ProductKey)
		}
		if out.NextCursor == "" {
			if strings.Contains(line, "nextCursor") || !strings.HasPrefix(line, "5 of 25 products: ") {
				t.Errorf("last page: %q", line)
			}
			break
		}
		if !strings.Contains(line, "more with nextCursor") {
			t.Errorf("summary %q", line)
		}
		args = map[string]any{"cursor": out.NextCursor, "limit": 99} // the cursor keeps its size
		if pages > 5 {
			t.Fatal("no last page")
		}
	}
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	if pages != 3 || len(keys) != 25 || len(slices.Compact(sorted)) != 25 || !slices.Contains(keys, "virtual-machine") {
		t.Errorf("%d pages, keys %v", pages, keys)
	}
	var queries []string
	for _, r := range g.Requests("GET", "/v2/products") {
		queries = append(queries, r.Query)
	}
	if strings.Join(queries, " ") != "page=0&size=10 page=1&size=10 page=2&size=10" {
		t.Errorf("queries %v", queries)
	}
	// Without a limit, the default page.
	var out ProductList
	ok(t, cs, "emma_products_list", nil, &out)
	if len(out.Items) != 20 || out.NextCursor == "" {
		t.Errorf("default page: %d items", len(out.Items))
	}
}

// JSON has one number type: a client may send the integer limit as 3.0 or
// 1e1. go-sdk v1.9.0 let it pass the schema, then failed to decode it.
func TestProductsList_IntegerAsFloat(t *testing.T) {
	cs, _ := catalogServer(t)
	for limit, want := range map[string]int{"3.0": 3, "1e1": 10} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_products_list",
			Arguments: json.RawMessage(`{"limit":` + limit + `}`)})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("limit %s: error %s", limit, text(t, res))
		}
		var out ProductList
		decode(t, res.StructuredContent, &out)
		if len(out.Items) != want {
			t.Errorf("limit %s: %d items", limit, len(out.Items))
		}
	}
}

func TestProductsList_Errors(t *testing.T) {
	cs, g := catalogServer(t)
	for _, c := range []string{"nope", "eyJwIjowLCJzIjoxMH0", "eyJwIjoxLCJzIjoxMDF9"} { // garbage, page 0, size 101
		fails(t, cs, "emma_products_list", map[string]any{"cursor": c}, toolerr.CodeUsage, "is not one this server returned")
	}
	// The input schema bounds limit: the SDK refuses before the handler.
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_products_list", Arguments: map[string]any{"limit": 101}}); err != nil || !res.IsError {
		t.Errorf("limit 101 accepted: %v", err)
	}
	g.On("GET", "/v2/products", testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"no"}`))
	fails(t, cs, "emma_products_list", nil, toolerr.CodeAuth, "no")
	var out ProductList
	g.On("GET", "/v2/products", testutil.Reply(http.StatusOK, `{"content":null,"number":0,"size":20,"last":true,"totalElements":0,"totalPages":0}`))
	if line := ok(t, cs, "emma_products_list", nil, &out); out.Items == nil || line != "0 of 0 products: " {
		t.Errorf("empty: %q %+v", line, out)
	}
}

func TestProductGet(t *testing.T) {
	cs, g := catalogServer(t)
	var out ProductInfo
	line := ok(t, cs, "emma_product_get", map[string]any{"key": "virtual-machine"}, &out)
	if out.Product.ProductKey != "virtual-machine" || out.Shapes != nil || len(out.Schema.Properties) != len(out.Product.Attributes) ||
		!slices.Contains(out.Schema.Required, "providerComputeType") || !out.Schema.Properties["cpuCount"].XPriceDefining {
		t.Errorf("product %+v", out)
	}
	if line != "Product virtual-machine (Virtual Machine) · 14 attributes, 8 required" {
		t.Errorf("summary %q", line)
	}
	if n := len(g.Requests("POST", "{scope}/attribute-combinations")); n != 0 {
		t.Errorf("%d combination calls without shapes", n)
	}

	// Shapes of the default attributes (the price-defining sizes).
	line = ok(t, cs, "emma_product_get", map[string]any{"key": "virtual-machine", "shapes": map[string]any{}}, &out)
	if out.Shapes == nil || out.Shapes.Total != 64 || len(out.Shapes.Items) != 64 || out.Shapes.Items[0]["cpuCount"] != 2.0 ||
		!slices.Equal(out.Shapes.Attributes, []string{"cpuCount", "ramSizeMb"}) {
		t.Errorf("shapes %+v", out.Shapes)
	}
	if !strings.HasSuffix(line, " · 64 shapes of cpuCount, ramSizeMb") {
		t.Errorf("summary %q", line)
	}
	// Named attributes and a selection reach the broker.
	ok(t, cs, "emma_product_get", map[string]any{"key": "virtual-machine",
		"shapes": map[string]any{"attributes": []string{"cpuCount", "ramSizeMb"}, "where": map[string]any{"spot": false, "cpuType": "SHARED"}}}, &out)
	reqs := g.Requests("POST", "{scope}/attribute-combinations")
	var body struct {
		Products []struct {
			AttributeKeys []string `json:"attributeKeys"`
			EphemeralID   string   `json:"ephemeralId"`
		} `json:"products"`
		Selections []struct {
			AttributeKey string `json:"attributeKey"`
			EphemeralID  string `json:"ephemeralId"`
			Value        any    `json:"value"`
		} `json:"selections"`
	}
	if err := json.Unmarshal([]byte(reqs[len(reqs)-1].Body), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Selections) != 2 || body.Selections[0].AttributeKey != "cpuType" || body.Selections[0].Value != "SHARED" ||
		body.Selections[1].Value != false || body.Selections[0].EphemeralID != body.Products[0].EphemeralID {
		t.Errorf("request %+v", body)
	}
	if !strings.Contains(reqs[len(reqs)-1].Query, "size=100") {
		t.Errorf("query %q", reqs[len(reqs)-1].Query)
	}
}

func TestProductGet_Errors(t *testing.T) {
	cs, g := catalogServer(t)
	e := fails(t, cs, "emma_product_get", map[string]any{"key": "nosuch"}, toolerr.CodeUsage, `unknown product "nosuch"`)
	if !strings.Contains(e.Message, "emma_products_list") {
		t.Errorf("message %q", e.Message)
	}
	fails(t, cs, "emma_product_get", map[string]any{"key": "network", "shapes": map[string]any{}}, toolerr.CodeUsage,
		`product "network" has no price-defining attributes`)
	g.On("POST", "{scope}/attribute-combinations", testutil.Reply(http.StatusBadRequest, `{"code":"UNKNOWN_ATTRIBUTE","message":"no such attribute x"}`))
	fails(t, cs, "emma_product_get", map[string]any{"key": "virtual-machine", "shapes": map[string]any{"attributes": []string{"x"}}},
		"UNKNOWN_ATTRIBUTE", "no such attribute")
}

// planOut is a PlanTemplate as a client reads it: a line's attributes are
// one object.
type planOut struct {
	Plan struct {
		Name     string `json:"name"`
		Products []struct {
			ProductKey string         `json:"productKey"`
			Attributes map[string]any `json:"attributes"`
		} `json:"products"`
	} `json:"plan"`
	Needs  []planfile.Need `json:"needs"`
	Reused []Reused        `json:"reused"`
}

func TestProductTemplate(t *testing.T) {
	cs, g := catalogServer(t)
	var out planOut
	line := ok(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "provider": "aws", "location": "af-south-1",
		"name": "web", "attributes": map[string]any{"providerComputeType": "t3.small", "cpuCount": 2, "ramSizeMb": 4096}}, &out)
	var keys []string
	for _, l := range out.Plan.Products {
		keys = append(keys, l.ProductKey)
	}
	if strings.Join(keys, ",") != "virtual-machine,volume,security-group,subnet,subnetwork,network,sg-rule-emma-management" {
		t.Errorf("lines %v", keys)
	}
	vm := out.Plan.Products[0].Attributes
	if vm["connectorName"] != "aws" || vm["dataCenterName"] != "af-south-1" || vm["providerComputeType"] != "t3.small" ||
		vm["templateId"] == nil || vm["providerAccountId"] != testutil.Accounts["aws"][0] || out.Plan.Name != "web" {
		t.Errorf("machine %v", vm)
	}
	var open []string
	for _, n := range out.Needs {
		open = append(open, n.Path+" "+n.Role)
	}
	if strings.Join(open, ";") != "products[0].attributes.customerKey the product asked for;"+
		"products[1].attributes.providerDiskType created with products[0];products[3].attributes.cidr needed by products[0];"+
		"products[4].attributes.addressSpace needed by products[3]" {
		t.Errorf("needs %v", open)
	}
	if out.Reused == nil || len(out.Reused) != 0 {
		t.Errorf("reused %v", out.Reused)
	}
	if line != "Plan web · 7 lines: virtual-machine, volume, security-group, subnet, subnetwork, network, sg-rule-emma-management · "+
		"0 reused · needs products[0].attributes.customerKey, products[1].attributes.providerDiskType, products[3].attributes.cidr, "+
		"products[4].attributes.addressSpace" {
		t.Errorf("summary %q", line)
	}
	// The machine's values were sent to the platform before it resolved the rest.
	if body := g.Requests("POST", "{scope}/configuration-resolutions")[0].Body; !strings.Contains(body, `"t3.small"`) {
		t.Errorf("configuration request %s", body)
	}

	// use: a running network replaces the network line.
	line = ok(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1",
		"use": map[string]any{"network": testutil.NetworkID}}, &out)
	if len(out.Reused) != 1 || out.Reused[0] != (Reused{ProductKey: "network", InstanceID: testutil.NetworkID, By: "use"}) ||
		!strings.Contains(line, "· 6 lines: ") || !strings.HasPrefix(out.Plan.Name, "virtual-machine-") {
		t.Errorf("reused %+v; %q", out.Reused, line)
	}

	// A running subnet replaces the subnet and the chain only it needed:
	// no subnetwork line, so no address space to ask for.
	g.On("GET", "{scope}/product-instances/"+testutil.NetworkID, testutil.Reply(http.StatusOK,
		strings.Replace(string(testutil.Fixture("instance.json")), `"productKey": "network"`, `"productKey": "subnet"`, 1)))
	out = planOut{}
	ok(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1",
		"use": map[string]any{"subnet": testutil.NetworkID}}, &out)
	for _, l := range out.Plan.Products {
		if l.ProductKey == "subnetwork" || l.ProductKey == "subnet" {
			t.Errorf("reused subnet: the plan still has a %s line", l.ProductKey)
		}
	}
	for _, n := range out.Needs {
		if n.Attribute == "addressSpace" || n.Attribute == "cidr" {
			t.Errorf("reused subnet still needs %s", n.Path)
		}
	}

	// Unplaced, a network is one line and needs nothing.
	out = planOut{}
	line = ok(t, cs, "emma_product_template", map[string]any{"key": "network", "name": "net"}, &out)
	if len(out.Plan.Products) != 1 || len(out.Needs) != 0 || !strings.HasSuffix(line, "· nothing open") {
		t.Errorf("network %+v; %q", out, line)
	}
}

// bothEnds is h, a prerequisite resolution, that also states the edge of
// the recorded sg-rule-emma-management line to its security group from the
// group's end, as a dependent link of the rule, the way dev answers for a
// DigitalOcean machine.
func bothEnds(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		h(rec, r)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		const sg, rule = "00000000-0000-4000-8000-000000000707", "00000000-0000-4000-8000-00000000070a"
		answer["prerequisites"] = append(answer["prerequisites"].([]any), map[string]any{
			"productKey": "sg-rule-emma-management", "ephemeralIds": []string{rule}, "dependentEphemeralIds": []string{sg},
			"dependentLinks": []any{map[string]any{"dependentEphemeralId": sg, "edgeId": "00000000-0000-4000-8000-00000000070d",
				"role": "CHILD", "side": "FROM"}},
			"depth": 2, "nodeVersionId": "00000000-0000-4000-8000-000000000712", "productInstances": []any{}, "matchedAttributes": []any{},
			"quantityRequired": 1, "satisfiedBy": "ADDED"})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}
}

// TestProductTemplate_DOAndEMMA: a DO or EMMA template names the connector
// the platform orders the provider through (digitalocean, cloudstack), not
// the lower-cased code, and sends it to the platform; a link the platform
// states from both ends is written once. (The recorded answers derive aws's
// provider account; TestFillAccount_Connector in internal/product shows a
// DO template finding DO's.)
func TestProductTemplate_DOAndEMMA(t *testing.T) {
	for _, tc := range []struct{ provider, location, connector string }{
		{"DO", "ams3", "digitalocean"},
		{"EMMA", "fra1", "cloudstack"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			cs, g := catalogServer(t)
			g.On("POST", "{scope}/configuration-resolutions", testutil.ResolutionAt("configuration", tc.connector, tc.location))
			g.On("POST", "{scope}/prerequisite-resolutions", bothEnds(testutil.ResolutionAt("prerequisite", tc.connector, tc.location)))
			type line struct {
				ProductKey  string          `json:"productKey"`
				EphemeralID string          `json:"ephemeralId"`
				Links       []planfile.Link `json:"links"`
				Attributes  map[string]any  `json:"attributes"`
			}
			var out struct {
				Plan struct {
					Products []line `json:"products"`
				} `json:"plan"`
			}
			ok(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "provider": tc.provider, "location": tc.location,
				"attributes": map[string]any{"providerComputeType": "t3.small"}}, &out)
			lines := out.Plan.Products
			if len(lines) == 0 {
				t.Fatal("no lines")
			}
			if body := g.Requests("POST", "{scope}/configuration-resolutions")[0].Body; !strings.Contains(body, `"`+tc.connector+`"`) {
				t.Errorf("configuration request %s", body)
			}
			vm := lines[0].Attributes
			if vm["connectorName"] != tc.connector || vm["dataCenterName"] != tc.location {
				t.Errorf("machine %v", vm)
			}
			byID := map[string]line{}
			for _, l := range lines {
				byID[l.EphemeralID] = l
			}
			for _, l := range lines {
				for _, k := range l.Links {
					other, found := byID[k.CounterpartEphemeralID]
					if !found {
						continue
					}
					for _, back := range other.Links {
						if back.CounterpartEphemeralID == l.EphemeralID && back.Side != k.Side {
							t.Errorf("%s and %s both state their link", l.ProductKey, other.ProductKey)
						}
					}
				}
			}
		})
	}
}

// TestProductTemplate_Shape: a placed compute type fills the values its
// row fixes and the caller left out, before the platform resolves the rest;
// a machine that takes an SSH key asks for one unless the caller named it.
func TestProductTemplate_Shape(t *testing.T) {
	cs, g := catalogServer(t)
	place := func(attrs map[string]any) planOut {
		t.Helper()
		var out planOut
		ok(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1",
			"attributes": attrs}, &out)
		return out
	}
	needs := func(out planOut) []string {
		var paths []string
		for _, n := range out.Needs {
			paths = append(paths, n.Path)
		}
		return paths
	}

	out := place(map[string]any{"providerComputeType": "t3.micro"})
	vm := out.Plan.Products[0].Attributes
	if vm["cpuType"] != "SHARED" || vm["cpuCount"] != 1.0 || vm["ramSizeMb"] != 2048.0 {
		t.Errorf("shape %v", vm)
	}
	if got := needs(out); !slices.Contains(got, "products[0].attributes.customerKey") || slices.Contains(got, "products[0].attributes.cpuCount") {
		t.Errorf("needs %v", got)
	}
	want := "the customerKey of one of the company's SSH keys"
	if !strings.Contains(fmt.Sprint(vm["customerKey"]), want) {
		t.Errorf("customerKey %v", vm["customerKey"])
	}
	// The type's row was read with the type selected, not combined, and
	// the configuration request carried the filled values.
	bodies := g.Requests("POST", "{scope}/attribute-combinations")
	if body := bodies[len(bodies)-1].Body; !strings.Contains(body, `"selections"`) || !strings.Contains(body, `"t3.micro"`) {
		t.Errorf("combinations request %s", body)
	}
	cfg := g.Requests("POST", "{scope}/configuration-resolutions")
	if body := cfg[len(cfg)-1].Body; !strings.Contains(body, `"SHARED"`) || !strings.Contains(body, `2048`) {
		t.Errorf("configuration request %s", body)
	}

	// The caller's values win; a named key, either form, is not asked for.
	out = place(map[string]any{"providerComputeType": "t3.micro", "cpuType": "HPC", "customerKey": "7"})
	if vm = out.Plan.Products[0].Attributes; vm["cpuType"] != "HPC" || vm["cpuCount"] != 1.0 || vm["customerKey"] != "7" {
		t.Errorf("caller's values %v", vm)
	}
	out = place(map[string]any{"sshKeyId": 7})
	if vm = out.Plan.Products[0].Attributes; vm["customerKey"] != nil || vm["cpuType"] != "STANDARD" {
		t.Errorf("sshKeyId %v", vm)
	}

	// Rows that disagree, or more than a page of them, leave the value alone.
	g.On("POST", "{scope}/attribute-combinations", testutil.Reply(http.StatusOK, `{"content":[`+
		`{"values":[{"attributeKey":"cpuType","value":"SHARED"},{"attributeKey":"cpuCount","value":2}]},`+
		`{"values":[{"attributeKey":"cpuType","value":"HPC"},{"attributeKey":"cpuCount","value":2}]}],"totalElements":2}`))
	if vm = place(map[string]any{"providerComputeType": "x"}).Plan.Products[0].Attributes; vm["cpuType"] != "STANDARD" || vm["cpuCount"] != 2.0 {
		t.Errorf("disagreeing rows %v", vm)
	}
	g.On("POST", "{scope}/attribute-combinations", testutil.Reply(http.StatusOK,
		`{"content":[{"values":[{"attributeKey":"cpuType","value":"SHARED"}]}],"totalElements":40}`))
	if vm = place(map[string]any{"providerComputeType": "x"}).Plan.Products[0].Attributes; vm["cpuType"] != "STANDARD" {
		t.Errorf("partial page %v", vm)
	}
}

func TestProductTemplate_Errors(t *testing.T) {
	cs, g := catalogServer(t)
	g.On("GET", "{scope}/product-instances/00000000-0000-4000-8000-0000000009aa", testutil.Reply(http.StatusNotFound, "instance-gone.json"))
	for _, tc := range []struct {
		args       map[string]any
		code, want string
	}{
		{map[string]any{"key": "virtual-machine", "provider": "AWS"}, toolerr.CodeUsage, "provider and location go together"},
		{map[string]any{"key": "nosuch"}, toolerr.CodeUsage, `unknown product "nosuch"`},
		{map[string]any{"key": "virtual-machine", "provider": "NOPE", "location": "x"}, toolerr.CodeUsage, `provider "NOPE" has no orderable location; providers: AWS`},
		{map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "mars-1"}, toolerr.CodeUsage, `location "mars-1" is not an orderable location of AWS`},
		{map[string]any{"key": "virtual-machine", "use": map[string]any{"subnet": "not-a-uuid"}}, toolerr.CodeUsage, `use subnet="not-a-uuid"`},
		{map[string]any{"key": "virtual-machine", "use": map[string]any{"": testutil.NetworkID}}, toolerr.CodeUsage, "no productKey"},
		{map[string]any{"key": "virtual-machine", "use": map[string]any{"subnet": testutil.NetworkID}}, toolerr.CodeUsage,
			"that instance is a network, not a subnet"},
		{map[string]any{"key": "virtual-machine", "use": map[string]any{"subnet": "00000000-0000-4000-8000-0000000009aa"}}, toolerr.CodeNotFound, "not found"},
		{map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1", "attributes": map[string]any{"providerComputeType": "cx99"}},
			toolerr.CodeUsage, "providerComputeType cx99 is not sold at AWS/af-south-1: emma_compute_types lists the ones that are"},
	} {
		fails(t, cs, "emma_product_template", tc.args, tc.code, tc.want)
	}
	// A member created with the machine cannot be reused.
	g.On("GET", "{scope}/product-instances/"+testutil.NetworkID, testutil.Reply(http.StatusOK,
		strings.Replace(string(testutil.Fixture("instance.json")), `"productKey": "network"`, `"productKey": "volume"`, 1)))
	fails(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine", "use": map[string]any{"volume": testutil.NetworkID}},
		toolerr.CodeUsage, "use volume: a volume is created with products[0] and cannot be reused")
	// A refused resolution passes the platform's code through.
	g.On("POST", "{scope}/prerequisite-resolutions", testutil.Reply(http.StatusUnprocessableEntity, `{"code":"PREREQUISITE_UNRESOLVABLE","message":"cannot"}`))
	fails(t, cs, "emma_product_template", map[string]any{"key": "virtual-machine"}, "PREREQUISITE_UNRESOLVABLE", "cannot")
}

func TestComputeTypes(t *testing.T) {
	cs, g := catalogServer(t)
	var out ComputeTypes
	line := ok(t, cs, "emma_compute_types", map[string]any{"key": "virtual-machine", "provider": "aws", "location": "af-south-1"}, &out)
	if out.ProviderCode != "AWS" || out.Location != "af-south-1" || out.Total != 6 || len(out.Items) != 6 ||
		out.Items[0]["providerComputeType"] != "t3.small" || out.Items[0]["ramSizeMb"] != 4096.0 {
		t.Errorf("types %+v", out)
	}
	if !strings.HasPrefix(line, "6 compute types of virtual-machine at AWS af-south-1, cheapest first: t3.small, t4g.small, t3.micro, ") ||
		!strings.HasSuffix(line, ", …") {
		t.Errorf("summary %q", line)
	}
	body := g.Requests("POST", "{scope}/attribute-combinations")[0].Body
	for _, part := range []string{`"attributeKeys":["providerComputeType","cpuType","cpuCount","ramSizeMb"]`, `"value":"AWS"`, `"value":"af-south-1"`} {
		if !strings.Contains(body, part) {
			t.Errorf("request lacks %s: %s", part, body)
		}
	}
}

func TestComputeTypes_Errors(t *testing.T) {
	cs, g := catalogServer(t)
	fails(t, cs, "emma_compute_types", map[string]any{"key": "network", "provider": "AWS", "location": "af-south-1"}, toolerr.CodeUsage,
		`product "network" has no providerComputeType`)
	fails(t, cs, "emma_compute_types", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "x"}, toolerr.CodeUsage,
		`location "x" is not an orderable location of AWS`)
	fails(t, cs, "emma_compute_types", map[string]any{"key": "nosuch", "provider": "AWS", "location": "x"}, toolerr.CodeUsage, "unknown product")
	g.On("GET", "/v2/orderable-locations", testutil.Reply(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","message":"down"}`))
	fails(t, cs, "emma_compute_types", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1"}, toolerr.CodeUnknown, "down")
	g.On("GET", "/v2/orderable-locations", testutil.Reply(http.StatusOK, "orderable-locations.json"))
	g.On("POST", "{scope}/attribute-combinations", testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"needs MANAGE"}`))
	fails(t, cs, "emma_compute_types", map[string]any{"key": "virtual-machine", "provider": "AWS", "location": "af-south-1"}, toolerr.CodeAuth, "needs MANAGE")
}

func TestCheapest(t *testing.T) {
	cs, g := catalogServer(t)
	var out Cheapest
	line := ok(t, cs, "emma_cheapest", map[string]any{"key": "virtual-machine"}, &out)
	if line != "virtual-machine at AWS af-south-1 t3.small · EUR 5.49/month (cheapest of 4)" {
		t.Errorf("summary %q", line)
	}
	if out.Total != 4 || len(out.Items) != 4 || out.Items[0].ChosenConfiguration == nil {
		t.Errorf("cheapest %+v", out)
	}
	for i := 1; i < len(out.Items); i++ {
		if out.Items[i].MonthlyAmount < out.Items[i-1].MonthlyAmount {
			t.Errorf("not cheapest first: %+v", out.Items)
		}
	}
	// One price request per CPU type, each with the machine at ≥ 1 CPU and
	// 1024 MB and its volume.
	reqs := g.Requests("POST", "{scope}/prices")
	if len(reqs) != 3 {
		t.Fatalf("%d price requests", len(reqs))
	}
	for _, r := range reqs {
		if !strings.Contains(r.Body, `{"attributeKey":"cpuCount","value":1}`) || !strings.Contains(r.Body, `"productKey":"volume"`) ||
			strings.Contains(r.Body, "perPlace") {
			t.Errorf("price request %s", r.Body)
		}
	}
	ok(t, cs, "emma_cheapest", map[string]any{"key": "virtual-machine", "perPlace": 3}, &out)
	if r := g.Requests("POST", "{scope}/prices"); !strings.Contains(r[len(r)-1].Body, `"perPlace":3`) || out.Total <= 4 {
		t.Errorf("perPlace: %d rows, request %s", out.Total, r[len(r)-1].Body)
	}
	// Nothing priced.
	g.On("POST", "{scope}/prices", testutil.Reply(http.StatusOK, `{"currency":"EUR","variants":[],"lines":[]}`))
	if line := ok(t, cs, "emma_cheapest", map[string]any{"key": "network"}, &out); line != "No place prices network" || out.Items == nil {
		t.Errorf("empty: %q %+v", line, out)
	}
}

func TestCheapest_Errors(t *testing.T) {
	cs, g := catalogServer(t)
	fails(t, cs, "emma_cheapest", map[string]any{"key": "nosuch"}, toolerr.CodeUsage, "unknown product")
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_cheapest", Arguments: map[string]any{"key": "virtual-machine", "perPlace": 11}}); err != nil || !res.IsError {
		t.Errorf("perPlace 11 accepted: %v", err)
	}
	g.On("POST", "{scope}/prices", testutil.Reply(http.StatusBadRequest, `{"code":"BAD_REQUEST","message":"refused"}`))
	e := fails(t, cs, "emma_cheapest", map[string]any{"key": "virtual-machine"}, "BAD_REQUEST", "refused")
	if e.Details["status"] != float64(http.StatusBadRequest) {
		t.Errorf("details %v", e.Details)
	}
	g.On("POST", "{scope}/configuration-resolutions", testutil.Reply(http.StatusConflict, `{"code":"CONFLICT","message":"busy"}`))
	fails(t, cs, "emma_cheapest", map[string]any{"key": "virtual-machine"}, toolerr.CodeConflict, "busy")
}

func TestProviderAccounts(t *testing.T) {
	cs, g := catalogServer(t)
	var out ProviderAccounts
	line := ok(t, cs, "emma_provider_accounts", nil, &out)
	if len(out.Items) != 9 || out.Items[0].ProviderAccountID != testutil.Accounts["aws"][0] || out.Items[2].ProviderAccountID != "" ||
		len(out.Items[2].ProviderAccountIDs) != 2 || out.Items[5].ConnectorName != "digitalocean" || out.Items[8].ConnectorName != "two-b" {
		t.Errorf("accounts %+v", out.Items)
	}
	want := "9 connectors: AWS " + testutil.Accounts["aws"][0] + "; AZURE " + testutil.Accounts["azure"][0] + "; GCP one of " +
		strings.Join(testutil.Accounts["gcp"], ", ") + "; MEGAPORT (none needed); OVH (no account connected); DO " +
		testutil.Accounts["digitalocean"][0] + "; EMMA (none needed); TWO (none needed); TWO (none needed)"
	if line != want {
		t.Errorf("summary\n got %q\nwant %q", line, want)
	}
	g.On("GET", "{scope}/orderable-providers", testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"needs MANAGE"}`))
	e := fails(t, cs, "emma_provider_accounts", nil, toolerr.CodeAuth, "needs MANAGE")
	if e.Details["reason"] != "FORBIDDEN" {
		t.Errorf("details %v", e.Details)
	}
}

// TestCatalog_NoCredentials: every catalogue tool fails AUTH, through the
// same outputSchema, before calling the API.
func TestCatalog_NoCredentials(t *testing.T) {
	g := testutil.NewGateway(t)
	g.Catalog()
	cs := connect(t, New(serviceApp(g, ""), Options{}))
	args := map[string]map[string]any{
		"emma_product_get": {"key": "network"}, "emma_product_template": {"key": "network"},
		"emma_compute_types": {"key": "virtual-machine", "provider": "AWS", "location": "af-south-1"}, "emma_cheapest": {"key": "network"},
	}
	for _, name := range catalogTools {
		fails(t, cs, name, args[name], toolerr.CodeAuth, "no credentials")
	}
	if g.Issues.Load() != 0 {
		t.Error("a token was asked for")
	}
}
