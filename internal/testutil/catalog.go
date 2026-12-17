package testutil

// The /v2 routes of the fake gateway. The fixtures in testdata/ are copied
// from emma-cli-v3 internal/testutil/testdata (origin/main ec5c3bd), which
// recorded them on dev and scrubbed them (from the SDK's testdata/dev where
// the SDK has them); so are Resolution, AccountResolution, Accounts,
// Combinations and Prices, adapted: the recorded machine's line id is
// replaced with the request's, as the broker echoes it, instead of the
// CLI's test minting that id.

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Request is one request the gateway saw on a route installed with On.
type Request struct {
	Method, Path, Query string
	Body                string
	// Key is the request's Idempotency-Key header.
	Key string
}

// Scope is the path prefix of the fake project's scoped routes.
func (g *Gateway) Scope() string {
	return "/external/v2/companies/" + g.Company.String() + "/project-groups/" + g.Group.String() +
		"/projects/" + g.Project.String()
}

// path expands "{scope}" and "/v2/" as On takes a path.
func (g *Gateway) path(p string) string {
	switch {
	case strings.HasPrefix(p, "{scope}"):
		return g.Scope() + strings.TrimPrefix(p, "{scope}")
	case strings.HasPrefix(p, "/v2/"):
		return "/external" + p
	}
	return p
}

// On answers method and path (exact, no query) with h, replacing an earlier
// handler. A path starting with "{scope}" is under [Gateway.Scope]; one
// starting with "/v2/" under /external.
func (g *Gateway) On(method, path string, h http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.routes[method+" "+g.path(path)] = h
}

// Requests returns the requests seen on method and path (as On takes it).
func (g *Gateway) Requests(method, path string) []Request {
	path = g.path(path)
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Request
	for _, r := range g.requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// route serves r when a handler is installed for it, and reports whether
// it did. A request without a bearer token is refused with 401.
func (g *Gateway) route(w http.ResponseWriter, r *http.Request) bool {
	g.mu.Lock()
	h := g.routes[r.Method+" "+r.URL.Path]
	g.mu.Unlock()
	if h == nil {
		return false
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	g.mu.Lock()
	g.requests = append(g.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body),
		Key: r.Header.Get("Idempotency-Key")})
	g.mu.Unlock()
	if !g.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED", "message": "no token"})
		return true
	}
	h(w, r)
	return true
}

// Fixture ids.
const (
	// NetworkID is a running network instance (testdata/instance.json).
	NetworkID = "00000000-0000-4000-8000-00000000010a"
	// recordedLine is the machine's line in the recorded resolutions.
	recordedLine = "00000000-0000-4000-8000-0000000e0001"
)

// Catalog installs the routes the catalogue and lookup tools call: the
// products (paged by the size asked), the network and virtual-machine
// products and the products a machine needs, placement, the configuration
// and prerequisite resolutions ([Resolution]), the combinations
// ([Combinations]), the orderable providers and their accounts
// ([AccountResolution]), the prices ([Prices]), and the instance NetworkID.
// The fixtures place a machine at AWS af-south-1.
func (g *Gateway) Catalog() {
	g.On("GET", "/v2/products", PagedFixture("products.json"))
	g.On("GET", "/v2/products/network", Reply(200, "product-network.json"))
	g.On("GET", "/v2/products/virtual-machine", Reply(200, "product-vm.json"))
	for _, k := range []string{"volume", "security-group", "subnet", "subnetwork", "sg-rule-emma-management"} {
		g.On("GET", "/v2/products/"+k, Reply(200, "product-"+k+".json"))
	}
	g.On("POST", "{scope}/configuration-resolutions", Resolution("configuration"))
	g.On("POST", "{scope}/prerequisite-resolutions", Resolution("prerequisite"))
	g.On("GET", "/v2/orderable-locations", Reply(200, "orderable-locations.json"))
	g.On("GET", "/v2/orderable-templates", Reply(200, "orderable-templates.json"))
	g.On("POST", "{scope}/attribute-combinations", Combinations())
	g.On("GET", "{scope}/orderable-providers", Reply(200, "orderable-providers.json"))
	g.On("POST", "{scope}/prices", Prices())
	g.On("GET", "{scope}/product-instances/"+NetworkID, Reply(200, "instance.json"))
}

// PagedFixture serves a recorded page's rows in pages of the size asked
// (20 by default), with the page totals.
func PagedFixture(name string) http.HandlerFunc {
	var pg map[string]json.RawMessage
	if err := json.Unmarshal(Fixture(name), &pg); err != nil {
		panic(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(pg["content"], &rows); err != nil {
		panic(err)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("size"))
		if per < 1 {
			per = 20
		}
		total := (len(rows) + per - 1) / per
		from, to := min(n*per, len(rows)), min((n+1)*per, len(rows))
		writeJSON(w, http.StatusOK, map[string]any{
			"content": rows[from:to], "number": n, "size": per, "last": n+1 >= total,
			"totalElements": len(rows), "totalPages": total,
		})
	}
}

// resolutionBody is what the resolutions are asked.
type resolutionBody struct {
	Products []struct {
		EphemeralID string `json:"ephemeralId"`
		ProductKey  string `json:"productKey"`
	} `json:"products"`
	Attributes []struct {
		AttributeKey string `json:"attributeKey"`
		EphemeralID  string `json:"ephemeralId"`
		Value        any    `json:"value"`
	} `json:"attributes"`
}

// Resolution answers POST …/{kind}-resolutions by the first product line
// of the body: testdata/{kind}-resolution-vm.json for a virtual-machine
// (recorded on dev for a Hetzner machine, scrubbed to aws af-south-1), its
// machine line the body's; for any other product, an answer that adds
// nothing. A configuration resolution whose only values are connectorName
// (the provider account lookup) is answered by [AccountResolution] with
// [Accounts].
func Resolution(kind string) http.HandlerFunc {
	return ResolutionAt(kind, "aws", "af-south-1")
}

// ResolutionAt is [Resolution] for a machine placed through connector at
// location: the recorded answers say connector where they say aws, and
// location where they say af-south-1. The provider account they derive
// stays aws's.
func ResolutionAt(kind, connector, location string) http.HandlerFunc {
	placed := strings.NewReplacer(`"aws"`, strconv.Quote(connector), `"af-south-1"`, strconv.Quote(location))
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body resolutionBody
		_ = json.Unmarshal(raw, &body)
		if kind == "configuration" && body.accountLookup() {
			AccountResolution(Accounts)(w, r)
			return
		}
		if len(body.Products) > 0 && body.Products[0].ProductKey == "virtual-machine" {
			out := strings.ReplaceAll(placed.Replace(string(Fixture(kind+"-resolution-vm.json"))), recordedLine, body.Products[0].EphemeralID)
			writeRaw(w, http.StatusOK, out)
			return
		}
		if kind == "prerequisite" {
			writeJSON(w, http.StatusOK, map[string]any{"prerequisites": []any{}})
			return
		}
		products := []map[string]any{}
		for _, p := range body.Products {
			products = append(products, map[string]any{"ephemeralId": p.EphemeralID, "productKey": p.ProductKey,
				"nodeVersionId": "00000000-0000-4000-8000-0000000006f0", "isFromRequest": true, "quantityRequired": 1})
		}
		writeJSON(w, http.StatusOK, map[string]any{"products": products, "autoResolvedAttributes": []any{},
			"openAttributes": []any{}, "resolvedByUserAttributes": []any{}})
	}
}

// accountLookup reports whether b is the provider account lookup: every
// value a connectorName.
func (b resolutionBody) accountLookup() bool {
	for _, a := range b.Attributes {
		if a.AttributeKey != "connectorName" {
			return false
		}
	}
	return len(b.Attributes) > 0
}

// Accounts are the fake project group's provider accounts per connector:
// one (derived) for aws, azure and digitalocean (DO's connector), two
// (left open) for gcp, none for ovh, cloudstack (EMMA's) and the two
// connectors of TWO. The aws account is the one the machine fixtures carry.
var Accounts = map[string][]string{
	"aws":          {"00000000-0000-4000-8000-000000000701"},
	"azure":        {"00000000-0000-4000-8000-000000000702"},
	"gcp":          {"00000000-0000-4000-8000-000000000703", "00000000-0000-4000-8000-000000000704"},
	"digitalocean": {"00000000-0000-4000-8000-0000000007a5"},
}

// AccountResolution answers the provider account lookup, a configuration
// resolution of virtual-machine lines each with only connectorName fixed,
// as dev does: a connector with one account gets it as providerAccountId
// resolvedBy DERIVED; one with several leaves providerAccountId open, its
// permittedValues the candidates; one with none, open and empty.
func AccountResolution(accounts map[string][]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body resolutionBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		products, auto, open := []any{}, []any{}, []any{}
		for _, p := range body.Products {
			products = append(products, map[string]any{"ephemeralId": p.EphemeralID, "productKey": p.ProductKey, "productName": "Virtual Machine",
				"nodeVersionId": "00000000-0000-4000-8000-0000000006f1", "quantity": 1, "isFromRequest": true, "quantityRequired": 1,
				"quantityToCreate": 1, "edges": []any{}})
		}
		for _, a := range body.Attributes {
			ids := accounts[fmt.Sprint(a.Value)]
			if ids == nil {
				ids = []string{}
			}
			if len(ids) == 1 {
				auto = append(auto, map[string]any{"ephemeralId": a.EphemeralID, "attributeKey": "providerAccountId",
					"displayName": "Provider Account", "value": ids[0], "isEditable": true, "permittedValues": ids, "resolvedBy": "DERIVED"})
				continue
			}
			open = append(open, map[string]any{"ephemeralId": a.EphemeralID, "attributeKey": "providerAccountId",
				"displayName": "Provider Account", "isMandatory": true, "isPriceDefining": false, "isDisabled": false, "permittedValues": ids})
		}
		writeJSON(w, http.StatusOK, map[string]any{"products": products, "autoResolvedAttributes": auto, "openAttributes": open,
			"resolvedByUserAttributes": []any{}})
	}
}

// Combinations answers POST …/attribute-combinations: the compute types
// at a location (testdata/combinations-vm-types.json, shaped like dev's
// Hetzner hel1 answer, scrubbed to aws af-south-1) when the body combines
// providerComputeType; the rows of one type, without that column, when it
// selects it; else the machine's cpu and ram shapes. Like dev, it refuses
// an attribute both selected and combined.
func Combinations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Products []struct {
				AttributeKeys []string `json:"attributeKeys"`
			} `json:"products"`
			Selections []struct {
				AttributeKey string `json:"attributeKey"`
				Value        any    `json:"value"`
			} `json:"selections"`
		}
		_ = json.Unmarshal(raw, &body)
		selected := map[string]any{}
		for _, sel := range body.Selections {
			selected[sel.AttributeKey] = sel.Value
		}
		combined := map[string]bool{}
		for _, p := range body.Products {
			for _, k := range p.AttributeKeys {
				if _, ok := selected[k]; ok {
					writeRaw(w, 400, `{"code":"BAD_REQUEST","message":"Action rejected: Validation error, an attribute cannot be both selected and requested as a combination column"}`)
					return
				}
				combined[k] = true
			}
		}
		switch ct, ok := selected["providerComputeType"]; {
		case ok:
			writeRaw(w, 200, computeTypeRows(fmt.Sprint(ct)))
		case combined["providerComputeType"]:
			Reply(200, "combinations-vm-types.json")(w, r)
		default:
			Reply(200, "combinations-vm.json")(w, r)
		}
	}
}

// computeTypeRows is the page of combinations-vm-types.json's rows of
// compute type ct, without the providerComputeType column.
func computeTypeRows(ct string) string {
	type value struct {
		EphemeralID  string `json:"ephemeralId"`
		AttributeKey string `json:"attributeKey"`
		Value        any    `json:"value"`
	}
	var pg struct {
		Content []struct {
			Values []value `json:"values"`
		} `json:"content"`
	}
	if err := json.Unmarshal(Fixture("combinations-vm-types.json"), &pg); err != nil {
		panic(err)
	}
	rows := []map[string][]value{}
	for _, row := range pg.Content {
		var keep []value
		match := false
		for _, v := range row.Values {
			if v.AttributeKey == "providerComputeType" {
				match = fmt.Sprint(v.Value) == ct
				continue
			}
			keep = append(keep, v)
		}
		if match {
			rows = append(rows, map[string][]value{"values": keep})
		}
	}
	b, err := json.Marshal(map[string]any{"content": rows, "totalElements": len(rows), "totalPages": 1, "number": 0, "size": len(rows)})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Prices answers POST …/prices by the cpuType of the first line:
// testdata/price-vm-{shared,standard,hpc}.json (shaped like dev's answers
// for a machine and its system volume, scrubbed), SHARED when the line has
// none. With candidates.perPlace above 1 it answers
// price-vm-{cpuType}-per-place.json where there is one, keeping at most
// perPlace variants per place. {{line0}} and {{line1}} in the fixture are
// the request's first two lines' ephemeralIds.
func Prices() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Products []struct {
				EphemeralID string `json:"ephemeralId"`
				Attributes  []struct {
					AttributeKey string `json:"attributeKey"`
					Value        any    `json:"value"`
				} `json:"attributes"`
			} `json:"products"`
			Candidates struct {
				PerPlace *int `json:"perPlace"`
			} `json:"candidates"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		cpuType := "shared"
		for i, p := range body.Products {
			for _, a := range p.Attributes {
				if i == 0 && a.AttributeKey == "cpuType" {
					cpuType = strings.ToLower(fmt.Sprint(a.Value))
				}
			}
		}
		name := "price-vm-" + cpuType + ".json"
		perPlace := 1
		if body.Candidates.PerPlace != nil && *body.Candidates.PerPlace > 1 {
			perPlace = *body.Candidates.PerPlace
			if _, err := fixtures.Open("testdata/price-vm-" + cpuType + "-per-place.json"); err == nil {
				name = "price-vm-" + cpuType + "-per-place.json"
			}
		}
		out := string(Fixture(name))
		if perPlace > 1 {
			out = keepPerPlace(out, perPlace)
		}
		for i, p := range body.Products {
			out = strings.ReplaceAll(out, fmt.Sprintf("{{line%d}}", i), p.EphemeralID)
		}
		writeRaw(w, http.StatusOK, out)
	}
}

// keepPerPlace drops from a price answer the variants ranked below n at
// their place: <key>#k with k > n.
func keepPerPlace(answer string, n int) string {
	var p map[string]any
	if err := json.Unmarshal([]byte(answer), &p); err != nil {
		panic(err)
	}
	variants, _ := p["variants"].([]any)
	kept := []any{}
	for _, v := range variants {
		id := fmt.Sprint(v.(map[string]any)["variantId"])
		if i := strings.LastIndex(id, "#"); i >= 0 {
			if k, err := strconv.Atoi(id[i+1:]); err == nil && k > n {
				continue
			}
		}
		kept = append(kept, v)
	}
	p["variants"] = kept
	b, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return string(b)
}

//go:embed testdata/*.json testdata/*.yaml
var fixtures embed.FS

// Fixture returns testdata/name; it panics on an unknown name.
func Fixture(name string) []byte {
	b, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

// Reply answers status with body: a fixture name ending in .json, or raw
// JSON.
func Reply(status int, body string) http.HandlerFunc {
	raw := body
	if strings.HasSuffix(body, ".json") {
		raw = string(Fixture(body))
	}
	return func(w http.ResponseWriter, _ *http.Request) { writeRaw(w, status, raw) }
}

func writeRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
