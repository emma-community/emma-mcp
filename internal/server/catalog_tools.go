package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/lookup"
	"github.com/emma-community/emma-mcp/internal/planfile"
	"github.com/emma-community/emma-mcp/internal/product"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// The catalogue and lookup tools (README, Tools): every one
// reads and is idempotent; the platform is an open world.

// readAnnotations are the annotations of every read tool.
func readAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(true)}
}

// Page sizes of a list tool (README, Tools).
const (
	defaultLimit = 20
	maxLimit     = 100
)

// shapesPageSize is how many combinations product_get and compute_types
// return: one page; Total says how many there are.
const shapesPageSize = 100

// cursor is the opaque position of a list tool: the API's page and size.
type cursor struct {
	Page int `json:"p"`
	Size int `json:"s"`
}

func (c cursor) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// pageRequest is the page a list tool reads: the cursor's, which carries
// its own size, else the first page of limit items.
func pageRequest(limit int, cur string) (emma.PageRequest, error) {
	if cur == "" {
		if limit == 0 {
			limit = defaultLimit
		}
		return emma.PageRequest{Page: 0, Size: limit}, nil
	}
	var c cursor
	b, err := base64.RawURLEncoding.DecodeString(cur)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.Page < 1 || c.Size < 1 || c.Size > maxLimit {
		return emma.PageRequest{}, errclass.Usagef("cursor %q is not one this server returned: start again without a cursor", cur)
	}
	return emma.PageRequest{Page: c.Page, Size: c.Size}, nil
}

// nextCursor is the cursor of the page after pr, or "" after the last.
func nextCursor(pr emma.PageRequest, last *bool, totalPages int) string {
	if (last != nil && *last) || pr.Page+1 >= totalPages {
		return ""
	}
	return cursor{Page: pr.Page + 1, Size: pr.Size}.String()
}

// listInputSchema is the input schema of In with limit bounded and
// defaulted as the conventions say.
func listInputSchema[In any]() *jsonschema.Schema {
	s, err := jsonschema.For[In](schemaOptions)
	if err != nil {
		panic(err)
	}
	if p := s.Properties["limit"]; p != nil {
		p.Minimum, p.Maximum = new(float64(1)), new(float64(maxLimit))
		p.Default = json.RawMessage(fmt.Sprint(defaultLimit))
	}
	return s
}

// textResult is the one-line text of a successful call.
func textResult(format string, args ...any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, args...)}}}
}

// --- emma_products_list

type productsListInput struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"products per page, 1–100 (default 20)"`
	Cursor string `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// ProductList is a page of products.
type ProductList struct {
	Items      []emma.Product `json:"items" jsonschema:"the products: productKey is what every other tool takes as key"`
	NextCursor string         `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func (t tools) productsList() entry {
	return typed(&mcp.Tool{
		Name:  "emma_products_list",
		Title: "List products",
		Description: "List the products the platform offers (network, virtual-machine, data-volume…), a page at a time. " +
			"A product's productKey is the key of emma_product_get, emma_product_template, emma_compute_types and emma_cheapest.",
		InputSchema: listInputSchema[productsListInput](),
		Annotations: readAnnotations(),
	}, t.handleProductsList)
}

func (t tools) handleProductsList(ctx context.Context, _ *mcp.CallToolRequest, in productsListInput) (*mcp.CallToolResult, ProductList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), ProductList{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), ProductList{}, nil
	}
	pg, err := c.Products().List(ctx, pr)
	if err != nil {
		return toolerr.Result(err), ProductList{}, nil
	}
	out := ProductList{Items: pg.Content, NextCursor: nextCursor(pr, pg.Last, pg.TotalPages)}
	if out.Items == nil {
		out.Items = []emma.Product{}
	}
	keys := make([]string, 0, len(out.Items))
	for _, p := range out.Items {
		keys = append(keys, p.ProductKey)
	}
	more := ""
	if out.NextCursor != "" {
		more = " · more with nextCursor"
	}
	return textResult("%d of %d products: %s%s", len(keys), pg.TotalElements, strings.Join(keys, ", "), more), out, nil
}

// --- emma_product_get

type shapesInput struct {
	Attributes []string       `json:"attributes,omitempty" jsonschema:"attributes to combine, at most 8 (default: the price-defining sizes, such as cpuCount and ramSizeMb)"`
	Where      map[string]any `json:"where,omitempty" jsonschema:"keep the shapes with these values, attribute key to value; an attribute is combined or selected, not both"`
}

type productGetInput struct {
	Key    string       `json:"key" jsonschema:"the productKey, for example virtual-machine"`
	Shapes *shapesInput `json:"shapes,omitempty" jsonschema:"also list the valid combinations (shapes) of some attributes in this project; needs MANAGE"`
}

// ProductInfo is a product, the JSON Schema of its attributes, and its
// shapes when they were asked for.
type ProductInfo struct {
	Product *emma.ProductDetail `json:"product" jsonschema:"the product and the definition of each of its attributes"`
	Schema  planfile.JSONSchema `json:"schema" jsonschema:"JSON Schema (2020-12) of the attributes object of a plan line of this product; x-emma-price-defining marks the attributes that change the price"`
	Shapes  *product.Shapes     `json:"shapes,omitempty" jsonschema:"the first 100 valid combinations of the attributes asked for, when shapes was given"`
}

func (t tools) productGet() entry {
	return typed(&mcp.Tool{
		Name:  "emma_product_get",
		Title: "Get a product",
		Description: "Show a product, the definition of each of its attributes and their JSON Schema (the attributes of a plan line). " +
			"With shapes, also list the valid combinations of some of its attributes in this project " +
			"(for example the cpuCount and ramSizeMb pairs a virtual machine can have), narrowed by shapes.where.",
		Annotations: readAnnotations(),
	}, t.handleProductGet)
}

func (t tools) handleProductGet(ctx context.Context, _ *mcp.CallToolRequest, in productGetInput) (*mcp.CallToolResult, ProductInfo, error) {
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), ProductInfo{}, nil
	}
	d, err := product.Get(ctx, c, in.Key)
	if err != nil {
		return toolerr.Result(err), ProductInfo{}, nil
	}
	out := ProductInfo{Product: d, Schema: planfile.Schema(d)}
	summary := fmt.Sprintf("Product %s (%s) · %d attributes, %d required", d.ProductKey, d.Name, len(d.Attributes), len(out.Schema.Required))
	if in.Shapes != nil {
		out.Shapes, err = product.ShapesOf(ctx, c, d, in.Shapes.Attributes, in.Shapes.Where, emma.PageRequest{Size: shapesPageSize})
		if err != nil {
			return toolerr.Result(err), ProductInfo{}, nil
		}
		summary += fmt.Sprintf(" · %d shapes of %s", out.Shapes.Total, strings.Join(out.Shapes.Attributes, ", "))
	}
	return textResult("%s", summary), out, nil
}

// --- emma_product_template

type templateInput struct {
	Key        string            `json:"key" jsonschema:"the productKey, for example virtual-machine"`
	Provider   string            `json:"provider,omitempty" jsonschema:"provider code, for example HETZNER; with location, places the plan"`
	Location   string            `json:"location,omitempty" jsonschema:"location code (hel1, eu-west-3) or id at provider; with provider"`
	Name       string            `json:"name,omitempty" jsonschema:"plan and instance name (default KEY-xxxxxx); the other lines are NAME-THEIRKEY"`
	Attributes map[string]any    `json:"attributes,omitempty" jsonschema:"values of the product's own line, sent to the platform, which derives the other lines from them (for example providerComputeType)"`
	Use        map[string]string `json:"use,omitempty" jsonschema:"productKey to the id of a running instance of it, linked to instead of creating that line (and what only it needed)"`
}

// Reused is a running instance the plan links to instead of creating it.
type Reused struct {
	ProductKey string `json:"productKey"`
	InstanceID string `json:"instanceId"`
	By         string `json:"by" jsonschema:"who chose it: use, or the platform"`
}

// PlanTemplate is a starter plan and what is still open in it.
type PlanTemplate struct {
	Plan   *planfile.File  `json:"plan" jsonschema:"the plan: name and products, the product's line first, then what the platform says it needs, linked by ephemeralId"`
	Needs  []planfile.Need `json:"needs" jsonschema:"the values still to fill, each a <required: …> placeholder in plan; empty when the plan can be sent as is"`
	Reused []Reused        `json:"reused" jsonschema:"the running instances the plan links to instead of creating them"`
}

func (t tools) productTemplate() entry {
	return typed(&mcp.Tool{
		Name:  "emma_product_template",
		Title: "Plan template of a product",
		Description: "Build a starter plan for a product with its whole topology: its line, the products created with it " +
			"(a virtual machine's volume) and its prerequisites (subnet, security group, network…), linked, " +
			"with the values the platform settled and the provider account filled. Saves nothing; needs MANAGE. " +
			"provider and location place it (take them from emma_cheapest); attributes set values of the product's own line " +
			"(for example providerComputeType from emma_compute_types, which also fills the cpuType, cpuCount and ramSizeMb it fixes). " +
			"needs lists the values still to fill, a machine's SSH key (customerKey) and a new subnetwork's addressSpace among them. " +
			"use links a running instance (for example an existing subnet) instead of creating it.",
		Annotations: readAnnotations(),
	}, t.handleProductTemplate)
}

func (t tools) handleProductTemplate(ctx context.Context, _ *mcp.CallToolRequest, in templateInput) (*mcp.CallToolResult, PlanTemplate, error) {
	req := product.TemplateRequest{Key: in.Key, Provider: in.Provider, Location: in.Location, Name: in.Name,
		Attributes: in.Attributes, Use: map[string]uuid.UUID{}}
	for k, v := range in.Use {
		id, err := uuid.Parse(strings.TrimSpace(v))
		if k == "" {
			err = errors.New("no productKey")
		}
		if err != nil {
			return toolerr.Result(errclass.Usagef("use %s=%q: want a productKey and an instance id: %v", k, v, err)), PlanTemplate{}, nil
		}
		req.Use[k] = id
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanTemplate{}, nil
	}
	f, err := product.Template(ctx, c, req)
	if err != nil {
		return toolerr.Result(err), PlanTemplate{}, nil
	}
	out := PlanTemplate{Plan: f, Needs: f.Needs(), Reused: []Reused{}}
	for _, r := range f.Reused() {
		by := r.By
		if by == "--use" {
			by = "use"
		}
		out.Reused = append(out.Reused, Reused{ProductKey: r.ProductKey, InstanceID: r.InstanceID.String(), By: by})
	}
	keys := make([]string, 0, len(f.Products))
	for _, l := range f.Products {
		keys = append(keys, l.ProductKey)
	}
	open := "nothing open"
	if len(out.Needs) > 0 {
		paths := make([]string, 0, len(out.Needs))
		for _, n := range out.Needs {
			paths = append(paths, n.Path)
		}
		open = "needs " + strings.Join(paths, ", ")
	}
	return textResult("Plan %s · %d lines: %s · %d reused · %s", f.Name, len(keys), strings.Join(keys, ", "), len(out.Reused), open), out, nil
}

// --- emma_compute_types

type computeTypesInput struct {
	Key      string `json:"key" jsonschema:"the productKey, for example virtual-machine"`
	Provider string `json:"provider" jsonschema:"provider code, for example HETZNER"`
	Location string `json:"location" jsonschema:"location code (hel1, eu-west-3) or id at provider"`
}

// ComputeTypes are the compute types sold at one location.
type ComputeTypes struct {
	ProviderCode string           `json:"providerCode"`
	Location     string           `json:"location" jsonschema:"the location code, as dataCenterName of a plan line takes it"`
	Items        []map[string]any `json:"items" jsonschema:"cheapest first: providerComputeType and the cpuType, cpuCount and ramSizeMb it implies"`
	Total        int              `json:"total" jsonschema:"how many compute types there are; items holds the first 100"`
}

func (t tools) computeTypes() entry {
	return typed(&mcp.Tool{
		Name:  "emma_compute_types",
		Title: "Compute types at a location",
		Description: "List the compute types (providerComputeType) of a product sold at one location of a provider in this project, " +
			"with the CPU type, CPU count and RAM each implies, cheapest first as the platform ranks them " +
			"(no price: emma_cheapest prices them). Saves nothing; needs MANAGE.",
		Annotations: readAnnotations(),
	}, t.handleComputeTypes)
}

func (t tools) handleComputeTypes(ctx context.Context, _ *mcp.CallToolRequest, in computeTypesInput) (*mcp.CallToolResult, ComputeTypes, error) {
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), ComputeTypes{}, nil
	}
	s, loc, err := product.ComputeTypes(ctx, c, in.Key, in.Provider, in.Location, emma.PageRequest{Size: shapesPageSize})
	if err != nil {
		return toolerr.Result(err), ComputeTypes{}, nil
	}
	out := ComputeTypes{ProviderCode: loc.ProviderCode, Location: loc.Code, Items: s.Items, Total: s.Total}
	names := make([]string, 0, len(s.Items))
	for _, it := range s.Items {
		names = append(names, fmt.Sprint(it[lookup.AttrComputeType]))
	}
	const shown = 5
	list := strings.Join(names[:min(len(names), shown)], ", ")
	if len(names) > shown {
		list += ", …"
	}
	return textResult("%d compute types of %s at %s %s, cheapest first: %s", s.Total, in.Key, loc.ProviderCode, loc.Code, list), out, nil
}

// --- emma_cheapest

type cheapestInput struct {
	Key      string `json:"key" jsonschema:"the productKey, for example virtual-machine"`
	PerPlace int    `json:"perPlace,omitempty" jsonschema:"machines to list per place, cheapest first, 1–10 (default 1)"`
}

// Cheapest are the cheapest places and machines to order a product at.
type Cheapest struct {
	Items []lookup.Variant `json:"items" jsonschema:"cheapest first: place, compute type, shape and monthly price of the product and the members created with it; chosenConfiguration is every value the platform chose"`
	Total int              `json:"total" jsonschema:"how many there are; items holds the 10 cheapest"`
}

func (t tools) cheapest() entry {
	in, err := jsonschema.For[cheapestInput](schemaOptions)
	if err != nil {
		panic(err)
	}
	p := in.Properties["perPlace"]
	p.Minimum, p.Maximum, p.Default = new(float64(1)), new(float64(lookup.MaxPerPlace)), json.RawMessage("1")
	return typed(&mcp.Tool{
		Name:  "emma_cheapest",
		Title: "Cheapest places to order a product",
		Description: "Price a product, with the members the platform creates with it (a virtual machine's system volume), " +
			"at every place this project orders at, and list the 10 cheapest: provider, data centre (dataCenterName), " +
			"the compute type the platform chose there, its CPU and RAM (at least 1 CPU and 1024 MB), and the monthly price. " +
			"Prerequisites (a machine's network) are not priced. perPlace lists up to that many machines per place. " +
			"Saves nothing; needs MANAGE. Pass the provider, data centre and compute type to emma_product_template.",
		InputSchema: in,
		Annotations: readAnnotations(),
	}, t.handleCheapest)
}

func (t tools) handleCheapest(ctx context.Context, _ *mcp.CallToolRequest, in cheapestInput) (*mcp.CallToolResult, Cheapest, error) {
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), Cheapest{}, nil
	}
	if in.PerPlace == 0 {
		in.PerPlace = 1
	}
	variants, total, err := product.Cheapest(ctx, c, in.Key, in.PerPlace)
	if err != nil {
		return toolerr.Result(err), Cheapest{}, nil
	}
	out := Cheapest{Items: variants, Total: total}
	if len(variants) == 0 {
		return textResult("No place prices %s", in.Key), out, nil
	}
	v := variants[0]
	return textResult("%s at %s %s %s · %s %.2f/month (cheapest of %d)",
		in.Key, v.ProviderCode, v.DataCenterName, v.ProviderComputeType, v.Currency, v.MonthlyAmount, total), out, nil
}

// --- emma_provider_accounts

// ProviderAccounts are the provider accounts an order through each
// connector uses.
type ProviderAccounts struct {
	Items []lookup.ProviderAccount `json:"items" jsonschema:"per provider and connector: the providerAccountId a plan line carries, or the candidates when there are several"`
}

func (t tools) providerAccounts() entry {
	return typed(&mcp.Tool{
		Name:  "emma_provider_accounts",
		Title: "Provider accounts",
		Description: "List, for every provider this project orders through and each of its connectors, the provider account " +
			"an order there uses: the providerAccountId of a plan line. Where several accounts are connected, " +
			"providerAccountIds lists them and a plan line must name one. Saves nothing; needs MANAGE.",
		Annotations: readAnnotations(),
	}, t.handleProviderAccounts)
}

func (t tools) handleProviderAccounts(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, ProviderAccounts, error) {
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), ProviderAccounts{}, nil
	}
	accounts, err := lookup.ProviderAccounts(ctx, c)
	if err != nil {
		return toolerr.Result(err), ProviderAccounts{}, nil
	}
	parts := make([]string, 0, len(accounts))
	for _, a := range accounts {
		parts = append(parts, a.ProviderCode+" "+accountCell(a))
	}
	return textResult("%d connectors: %s", len(accounts), strings.Join(parts, "; ")), ProviderAccounts{Items: accounts}, nil
}

// accountCell says which account a connector orders with; copied from
// emma-cli-v3 internal/cli/lookups.go (origin/main ec5c3bd).
func accountCell(ac lookup.ProviderAccount) string {
	switch {
	case !ac.AccountRequired:
		return "(none needed)"
	case ac.ProviderAccountID != "":
		return ac.ProviderAccountID
	case len(ac.ProviderAccountIDs) == 0:
		return "(no account connected)"
	}
	return "one of " + strings.Join(ac.ProviderAccountIDs, ", ")
}
