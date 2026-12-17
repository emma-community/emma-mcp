// Package product answers the catalogue and lookup questions the tools ask:
// a product and its shapes, the compute types sold at a place, a starter
// plan with its topology, the cheapest places, the provider accounts.
//
// Copied from emma-cli-v3 internal/cli/product.go and internal/cli/lookups.go
// (origin/main 873f642), the logic of `emma product shapes | types |
// template | cheapest` and of fillAccount, members, pickLocation and
// pickTemplate, without the cobra commands and table rendering. Adapted:
// flags became request fields; usage errors name the tool arguments
// (provider, location, use, attributes, perPlace) rather than flags; an
// unknown product key is a usage error instead of the
// API's 404.
package product

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/lookup"
	"github.com/emma-community/emma-mcp/internal/planfile"
)

// Get reads one product's detail. An unknown key is a usage error.
func Get(ctx context.Context, c *emma.Client, key string) (*emma.ProductDetail, error) {
	d, err := c.Products().Get(ctx, key)
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil, errclass.Usagef("unknown product %q: emma_products_list lists the product keys", key)
	}
	return d, err
}

// maxShapeAttributes is how many attributes the broker combines at most.
const maxShapeAttributes = 8

// ShapeAttributes are the attributes shapes combines by default: the
// price-defining numeric ones that are not ids (sizes such as cpuCount and
// ramSizeMb, not templateId), else the price-defining ones; at most
// maxShapeAttributes.
func ShapeAttributes(d *emma.ProductDetail) []string {
	var numeric, priced []string
	for _, at := range d.Attributes {
		if at.IsPriceDefining == nil || !*at.IsPriceDefining {
			continue
		}
		priced = append(priced, at.AttributeKey)
		if (at.ValueType == "integer" || at.ValueType == "number") && !strings.HasSuffix(at.AttributeKey, "Id") {
			numeric = append(numeric, at.AttributeKey)
		}
	}
	if len(numeric) > 0 {
		priced = numeric
	}
	return priced[:min(len(priced), maxShapeAttributes)]
}

// Shapes is a page of the valid combinations of some of a product's
// attributes, one map of attribute key to value per combination.
type Shapes struct {
	// Attributes are the attributes combined.
	Attributes []string `json:"attributes" jsonschema:"the attributes combined"`
	// Items are the combinations of the page.
	Items []map[string]any `json:"items" jsonschema:"the combinations, one object of attribute key to value each"`
	// Total is the number of combinations of every page.
	Total int `json:"total" jsonschema:"how many combinations there are in all"`
}

// Combinations reads one page of the combinations of key's attrs, narrowed
// by where (attribute key to value), each combination flattened to a map:
// the request's single line makes the broker's ephemeralId of every value
// the same, so it is dropped. Saves nothing; needs MANAGE.
func Combinations(ctx context.Context, c *emma.Client, key string, attrs []string, where map[string]any, pr emma.PageRequest) (*Shapes, error) {
	line := uuid.New()
	req := emma.CombinationRequest{Products: []broker.CombinationProduct{{AttributeKeys: attrs, EphemeralId: line, ProductKey: key}}}
	if len(where) > 0 {
		keys := make([]string, 0, len(where))
		for k := range where {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		selections := make([]broker.KeyedAttributeValue, 0, len(keys))
		for _, k := range keys {
			selections = append(selections, broker.KeyedAttributeValue{AttributeKey: k, EphemeralId: line, Value: where[k]})
		}
		req.Selections = &selections
	}
	pg, err := c.Products().Combinations(ctx, req, pr)
	if err != nil {
		return nil, err
	}
	out := &Shapes{Attributes: attrs, Items: make([]map[string]any, 0, len(pg.Content)), Total: pg.TotalElements}
	for _, s := range pg.Content {
		row := make(map[string]any, len(s.Values))
		for _, v := range s.Values {
			row[v.AttributeKey] = v.Value
		}
		out.Items = append(out.Items, row)
	}
	return out, nil
}

// ShapesOf is `emma product shapes`: the combinations of attrs (default:
// [ShapeAttributes]) of the product d narrowed by where.
func ShapesOf(ctx context.Context, c *emma.Client, d *emma.ProductDetail, attrs []string, where map[string]any, pr emma.PageRequest) (*Shapes, error) {
	if len(attrs) == 0 {
		if attrs = ShapeAttributes(d); len(attrs) == 0 {
			return nil, errclass.Usagef("product %q has no price-defining attributes: name the attributes to combine in shapes.attributes", d.ProductKey)
		}
	}
	return Combinations(ctx, c, d.ProductKey, attrs, where, pr)
}

// typeAttributes are what compute types lists of a compute type: the type
// and the shape it implies, where the product has them.
var typeAttributes = []string{lookup.AttrComputeType, lookup.AttrCPUType, lookup.AttrCPUCount, lookup.AttrRAM}

// ComputeTypes is `emma product types`: the compute types of product key
// sold at one location of provider, cheapest first as the platform ranks
// them. Saves nothing; needs MANAGE.
func ComputeTypes(ctx context.Context, c *emma.Client, key, provider, location string, pr emma.PageRequest) (*Shapes, *emma.Location, error) {
	d, err := Get(ctx, c, key)
	if err != nil {
		return nil, nil, err
	}
	if !planfile.HasAttribute(d, lookup.AttrComputeType) {
		return nil, nil, errclass.Usagef("product %q has no %s: list its shapes with emma_product_get and shapes", key, lookup.AttrComputeType)
	}
	var attrs []string
	for _, k := range typeAttributes {
		if planfile.HasAttribute(d, k) {
			attrs = append(attrs, k)
		}
	}
	locs, err := c.Products().Locations(ctx)
	if err != nil {
		return nil, nil, err
	}
	loc, err := PickLocation(locs, provider, location)
	if err != nil {
		return nil, nil, err
	}
	s, err := Combinations(ctx, c, key, attrs, map[string]any{"providerCode": loc.ProviderCode, lookup.AttrDataCenter: loc.Code}, pr)
	if err != nil {
		return nil, nil, err
	}
	return s, loc, nil
}

// TemplateRequest is what `emma product template` takes.
type TemplateRequest struct {
	Key string
	// Provider and Location (a code or id), both or neither, place the plan.
	Provider, Location string
	// Name names the plan and the product's instance (default KEY-xxxxxx).
	Name string
	// Attributes are values of the product's own line, set before the
	// platform resolves the other lines from it.
	Attributes map[string]any
	// Use maps a product key to a running instance to link to instead of
	// creating a line of that product.
	Use map[string]uuid.UUID
}

// Template is `emma product template`: a starter plan of the product, the
// members created with it and its prerequisites, linked, with the values
// the platform settled and the provider account filled. Saves nothing;
// needs MANAGE.
func Template(ctx context.Context, c *emma.Client, r TemplateRequest) (*planfile.File, error) {
	if (r.Provider == "") != (r.Location == "") {
		return nil, errclass.Usagef("provider and location go together: give both, or neither")
	}
	d, err := Get(ctx, c, r.Key)
	if err != nil {
		return nil, err
	}
	in := planfile.TemplateInput{Product: d, Name: r.Name, ID: uuid.New()}
	if in.Name == "" {
		in.Name = r.Key + "-" + suffix()
	}
	if r.Location != "" {
		locs, err := c.Products().Locations(ctx)
		if err != nil {
			return nil, err
		}
		if in.Location, err = PickLocation(locs, r.Provider, r.Location); err != nil {
			return nil, err
		}
		in.Connector = lookup.Connector(ctx, c, in.Location.ProviderCode)
		if planfile.HasTemplate(d) {
			tpls, err := c.Products().Templates(ctx, in.Location.ProviderCode, in.Location.Code)
			if err != nil {
				return nil, err
			}
			in.Template = PickTemplate(tpls)
		}
	}
	file := planfile.Template(in)
	keys := make([]string, 0, len(r.Attributes))
	for k := range r.Attributes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		file.SetRoot(k, r.Attributes[k])
	}
	if err := fillShape(ctx, c, file, d, in.Location, r.Attributes); err != nil {
		return nil, err
	}
	if err := topology(ctx, c, file, r.Use); err != nil {
		return nil, err
	}
	if err := fillAccount(ctx, c, file); err != nil {
		return nil, err
	}
	requireKey(file, d, r.Attributes)
	requireAddressSpace(file)
	return file, nil
}

// shapePageSize bounds the rows fillShape reads of one compute type: one
// is usual, and more than a page of them cannot be told to agree.
const shapePageSize = 20

// fillShape gives the product line the values its compute type fixes
// (cpuType, cpuCount, ramSizeMb) that attrs does not set, read from the
// type's rows at loc as emma_compute_types lists them. Without it a
// SHARED-only type such as Hetzner's cx23 keeps the product's default
// cpuType, STANDARD, and the plan cannot be priced. A value the rows do not
// agree on stays as it was. It does nothing unless the plan is placed and
// attrs names the compute type.
func fillShape(ctx context.Context, c *emma.Client, file *planfile.File, d *emma.ProductDetail, loc *emma.Location, attrs map[string]any) error {
	ct, ok := attrs[lookup.AttrComputeType]
	if !ok || loc == nil {
		return nil
	}
	var keys []string // the catalogue refuses a column that is also selected
	for _, k := range typeAttributes {
		if k != lookup.AttrComputeType && planfile.HasAttribute(d, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	s, err := Combinations(ctx, c, d.ProductKey, keys, map[string]any{"providerCode": loc.ProviderCode,
		lookup.AttrDataCenter: loc.Code, lookup.AttrComputeType: ct}, emma.PageRequest{Size: shapePageSize})
	if err != nil {
		return err
	}
	if s.Total > len(s.Items) {
		return nil
	}
	rows := s.Items
	if len(rows) == 0 {
		return errclass.Usagef("%s %v is not sold at %s/%s: emma_compute_types lists the ones that are",
			lookup.AttrComputeType, ct, loc.ProviderCode, loc.Code)
	}
	for _, k := range keys {
		if _, set := attrs[k]; set {
			continue
		}
		v, agree := rows[0][k], true
		for _, row := range rows[1:] {
			agree = agree && fmt.Sprint(row[k]) == fmt.Sprint(v)
		}
		if agree && v != nil {
			file.SetRootFrom(k, v, "emma_compute_types")
		}
	}
	return nil
}

// Key attributes of a machine: customerKey is the CKM id of one of the
// company's SSH keys; sshKeyId is the same key's /v1/ssh-keys id, which an
// order may name it by instead.
const (
	attrCustomerKey = "customerKey"
	attrSSHKeyID    = "sshKeyId"
)

// requireKey makes the product line's SSH key a value the plan still needs
// when the product takes one and attrs names neither customerKey nor
// sshKeyId. The platform's configuration answer calls customerKey
// optional, but the catalogue refuses a machine without one
// (MISSING_PRODUCT_ATTRIBUTE, dev 2026-12-07), so the template asks for it
// rather than leave the agent to find out at plan check.
func requireKey(file *planfile.File, d *emma.ProductDetail, attrs map[string]any) {
	if !planfile.HasAttribute(d, attrCustomerKey) {
		return
	}
	if _, ok := attrs[attrCustomerKey]; ok {
		return
	}
	if _, ok := attrs[attrSSHKeyID]; ok {
		return
	}
	file.Require(attrCustomerKey, "string, the customerKey of one of the company's SSH keys (or drop it and set sshKeyId)")
}

// A subnetwork's address range: the platform calls it optional, with no
// default.
const (
	keySubnetwork    = "subnetwork"
	attrAddressSpace = "addressSpace"
)

// requireAddressSpace makes the addressSpace of every subnetwork line the
// plan creates a value it still needs. The platform's answers leave it out
// and plan check accepts the plan, but Hetzner's connector refuses a
// subnetwork without one ("invalid subnetwork", dev 2026-12-07), after the
// order is placed. A subnetwork the plan links to instead (use, or one the
// platform found) is not a line and is left alone.
func requireAddressSpace(file *planfile.File) {
	file.RequireOn(keySubnetwork, attrAddressSpace, "string, a CIDR range that holds the subnet's cidr, for example 10.20.0.0/16")
}

// topology asks the platform what file's product needs and adds it: the
// members created with it, its prerequisites, the details of their
// products, and each use instance, checked to be of its product.
func topology(ctx context.Context, c *emma.Client, file *planfile.File, use map[string]uuid.UUID) error {
	cfg, err := c.ResolveConfiguration(ctx, file.ConfigurationRequest())
	if err != nil {
		return err
	}
	prq, err := c.ResolvePrerequisites(ctx, file.PrerequisiteRequest(cfg))
	if err != nil {
		return err
	}
	t := planfile.Topology{Configuration: cfg, Prerequisites: prq, Products: map[string]*emma.ProductDetail{}, Use: use}
	if err := details(ctx, c, file, t); err != nil {
		return err
	}
	for key, id := range use {
		in, err := c.Instances().Get(ctx, id)
		if err != nil {
			return err
		}
		if in.ProductKey != key {
			return errclass.Usagef("use %s=%s: that instance is a %s, not a %s", key, id, in.ProductKey, key)
		}
	}
	if err := file.AddTopology(t); err != nil {
		return errclass.Usagef("%s", strings.ReplaceAll(err.Error(), "--use", "use"))
	}
	return nil
}

// details reads into t.Products the detail of every product the answers
// name but file's own.
func details(ctx context.Context, c *emma.Client, file *planfile.File, t planfile.Topology) error {
	for _, key := range planfile.ProductKeys(t.Configuration, t.Prerequisites) {
		if key == file.Products[0].ProductKey {
			continue
		}
		d, err := c.Products().Get(ctx, key)
		if err != nil {
			return err
		}
		t.Products[key] = d
	}
	return nil
}

// fillAccount gives the template's product line the provider account the
// platform left a placeholder without naming what it may be, from the
// account lookup of its connector: the account when there is one, the
// candidates in the placeholder when there are several.
func fillAccount(ctx context.Context, c *emma.Client, file *planfile.File) error {
	conn, ok := file.Value(lookup.AttrConnector)
	if !ok || !file.Unanswered(lookup.AttrProviderAccount) {
		return nil
	}
	accounts, err := lookup.ProviderAccounts(ctx, c)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(accounts, func(ac lookup.ProviderAccount) bool { return ac.ConnectorName == fmt.Sprint(conn) })
	switch {
	case i < 0:
	case accounts[i].ProviderAccountID != "":
		file.Fill(lookup.AttrProviderAccount, accounts[i].ProviderAccountID, "emma_provider_accounts")
	case len(accounts[i].ProviderAccountIDs) > 0:
		file.Offer(lookup.AttrProviderAccount, accounts[i].ProviderAccountIDs)
	}
	return nil
}

// Cheapest defaults of `emma product cheapest`: at least 1 CPU and 1024 MB,
// every CPU type, the 10 cheapest rows.
const (
	cheapestCPU   = 1
	cheapestRAM   = 1024
	CheapestLimit = 10
)

// Cheapest is `emma product cheapest KEY --per-place N` with the CLI's
// defaults: the product and the members created with it priced at every
// place the project orders at, cheapest first, perPlace machines per place.
// It returns at most [CheapestLimit] variants and how many there were.
// Saves nothing; needs MANAGE.
func Cheapest(ctx context.Context, c *emma.Client, key string, perPlace int) ([]lookup.Variant, int, error) {
	if perPlace < 1 || perPlace > lookup.MaxPerPlace {
		return nil, 0, errclass.Usagef("perPlace must be 1–%d", lookup.MaxPerPlace)
	}
	d, err := Get(ctx, c, key)
	if err != nil {
		return nil, 0, err
	}
	file := planfile.Template(planfile.TemplateInput{Product: d, Name: key + "-" + suffix(), ID: uuid.New()})
	q := lookup.Quote{Root: file.RootID(), PerPlace: perPlace}
	for _, s := range []struct {
		key   string
		value int
	}{{lookup.AttrCPUCount, cheapestCPU}, {lookup.AttrRAM, cheapestRAM}} {
		if planfile.HasAttribute(d, s.key) {
			file.SetRoot(s.key, s.value)
		}
	}
	if planfile.HasAttribute(d, lookup.AttrCPUType) {
		q.CPUTypes = planfile.PermittedValues(d, lookup.AttrCPUType)
	}
	if err := members(ctx, c, file); err != nil {
		return nil, 0, err
	}
	q.Lines = file.PriceLines()
	variants, err := lookup.Cheapest(ctx, c, q)
	if err != nil {
		return nil, 0, err
	}
	return variants[:min(len(variants), CheapestLimit)], len(variants), nil
}

// members adds to file the members the platform creates with its product
// (a machine's system volume), from the configuration resolution the
// template uses, without the prerequisites.
func members(ctx context.Context, c *emma.Client, file *planfile.File) error {
	cfg, err := c.ResolveConfiguration(ctx, file.ConfigurationRequest())
	if err != nil {
		return err
	}
	t := planfile.Topology{Configuration: cfg, Products: map[string]*emma.ProductDetail{}}
	if err := details(ctx, c, file, t); err != nil {
		return err
	}
	return file.AddTopology(t)
}

// suffix is six random hex digits for a default name.
func suffix() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// PickLocation finds the location of provider whose code or id is loc.
func PickLocation(locs []emma.Location, provider, loc string) (*emma.Location, error) {
	var codes []string
	for i, l := range locs {
		if !strings.EqualFold(l.ProviderCode, provider) {
			continue
		}
		if l.Code == loc || strings.EqualFold(l.Id.String(), loc) {
			return &locs[i], nil
		}
		codes = append(codes, l.Code)
	}
	if len(codes) == 0 {
		var providers []string
		for _, l := range locs {
			if !slices.Contains(providers, l.ProviderCode) {
				providers = append(providers, l.ProviderCode)
			}
		}
		slices.Sort(providers)
		return nil, errclass.Usagef("provider %q has no orderable location; providers: %s", provider, strings.Join(providers, ", "))
	}
	slices.Sort(codes)
	return nil, errclass.Usagef("location %q is not an orderable location of %s; its locations: %s", loc, provider, strings.Join(codes, ", "))
}

// PickTemplate picks the first OS template without a driver build
// (driverProfile NONE), else the first; nil when there are none. The CLI's
// pickTemplate with --template 0: the tool takes no template id.
func PickTemplate(tpls []emma.Template) *emma.Template {
	for i, t := range tpls {
		if t.DriverProfile == "NONE" {
			return &tpls[i]
		}
	}
	if len(tpls) == 0 {
		return nil
	}
	return &tpls[0]
}
