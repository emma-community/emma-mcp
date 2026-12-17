package planfile

// Copied from emma-cli-v3 internal/planfile/topology.go (origin/main 873f642).
// Left out: File.Set (the --set syntax); root.go has SetRoot.

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// A product is seldom orderable alone: a virtual machine is created with its
// system volume and needs a subnet and a security group, the subnet a
// subnetwork, the subnetwork a network. The platform says which, and the
// template writes what it says:
//
//	Template ──► ConfigurationRequest ──► ResolveConfiguration: the members created with the line
//	         ──► PrerequisiteRequest  ──► ResolvePrerequisites: the closed prerequisite chain,
//	                                      found in the estate or added, with each link's side
//	         ──► AddTopology: a line per member and added prerequisite, its links, its values
//
// Nothing here knows a product: the lines, their links and the values the
// platform settles come from the two answers; the product details only say
// which attributes a line must carry.

// Topology is what the platform answered for a template's line.
type Topology struct {
	// Configuration is the answer to [ConfigurationRequest]: the line and
	// the members created with it.
	Configuration *emma.Configuration
	// Prerequisites is the answer to [PrerequisiteRequest].
	Prerequisites *emma.Prerequisites
	// Products holds the detail of every product key the answers name
	// ([ProductKeys]).
	Products map[string]*emma.ProductDetail
	// Use maps a product key to a running instance the plan links to
	// instead of creating a line of that product (--use).
	Use map[string]uuid.UUID
}

// Known are the values of the product's line that are not placeholders:
// what the resolutions are asked about.
func (f *File) Known() []broker.ProductAttributeValue {
	var out []broker.ProductAttributeValue
	for _, at := range f.Products[0].Attributes {
		if !IsPlaceholder(at.Value) {
			out = append(out, broker.ProductAttributeValue{AttributeKey: at.Key, Value: at.Value})
		}
	}
	return out
}

// ConfigurationRequest asks which members the product's line is created
// with, its known values fixed.
func (f *File) ConfigurationRequest() emma.ConfigurationRequest {
	id := f.meta[0].id
	var attrs []broker.SuppliedAttributeValue
	for _, v := range f.Known() {
		attrs = append(attrs, broker.SuppliedAttributeValue{AttributeKey: v.AttributeKey, EphemeralId: id, Mode: broker.FIXED, Value: v.Value})
	}
	req := emma.ConfigurationRequest{Products: []broker.RequestedProduct{{EphemeralId: id, ProductKey: f.Products[0].ProductKey}}}
	if attrs != nil {
		req.Attributes = &attrs
	}
	return req
}

// PrerequisiteRequest asks what the product's line and the members cfg
// creates with it need, each with the values cfg settled for it.
func (f *File) PrerequisiteRequest(cfg *emma.Configuration) emma.PrerequisiteRequest {
	known := f.Known()
	root := emma.PrerequisiteLine{EphemeralId: f.meta[0].id, ProductKey: f.Products[0].ProductKey}
	if known != nil {
		root.Attributes = &known
	}
	req := emma.PrerequisiteRequest{Products: []emma.PrerequisiteLine{root}}
	vals := resolvedValues(cfg)
	for _, p := range members(cfg, f.meta[0].id) {
		line := emma.PrerequisiteLine{EphemeralId: p.EphemeralId, ProductKey: p.ProductKey}
		var attrs []broker.ProductAttributeValue
		for _, r := range vals[p.EphemeralId] {
			attrs = append(attrs, broker.ProductAttributeValue{AttributeKey: r.AttributeKey, Value: r.Value})
		}
		if attrs != nil {
			line.Attributes = &attrs
		}
		req.Products = append(req.Products, line)
	}
	return req
}

// ProductKeys are the keys of the products the answers add, other than the
// product's own, sorted: the details [File.AddTopology] needs.
func ProductKeys(cfg *emma.Configuration, prq *emma.Prerequisites) []string {
	var keys []string
	add := func(ps []broker.ResolvedProduct) {
		for _, p := range ps {
			if !slices.Contains(keys, p.ProductKey) {
				keys = append(keys, p.ProductKey)
			}
		}
	}
	if cfg != nil {
		add(cfg.Products)
	}
	if prq != nil && prq.AddedProducts != nil {
		add(prq.AddedProducts.Products)
	}
	sort.Strings(keys)
	return keys
}

// members are the products cfg creates with the line id: every product of
// the answer but the line, that the answer activates (quantityRequired 0 is
// a member ruled out).
func members(cfg *emma.Configuration, id uuid.UUID) []broker.ResolvedProduct {
	if cfg == nil {
		return nil
	}
	var out []broker.ResolvedProduct
	for _, p := range cfg.Products {
		if p.EphemeralId != id && active(p) {
			out = append(out, p)
		}
	}
	return out
}

func active(p broker.ResolvedProduct) bool {
	return p.QuantityRequired == nil || *p.QuantityRequired > 0
}

// resolvedValues are the values an answer settled, by line.
func resolvedValues(cfg *emma.Configuration) map[uuid.UUID][]broker.ResolvedAttribute {
	out := map[uuid.UUID][]broker.ResolvedAttribute{}
	if cfg == nil {
		return out
	}
	for _, r := range slices.Concat(cfg.AutoResolvedAttributes, cfg.ResolvedByUserAttributes) {
		out[r.EphemeralId] = append(out[r.EphemeralId], r)
	}
	return out
}

// answer indexes what the resolutions said about each line.
type answer struct {
	values map[uuid.UUID]map[string]broker.ResolvedAttribute
	open   map[uuid.UUID]map[string]broker.OpenAttribute
}

func (a *answer) add(cfg *emma.Configuration) {
	if cfg == nil {
		return
	}
	for id, rs := range resolvedValues(cfg) {
		for _, r := range rs {
			if a.values[id] == nil {
				a.values[id] = map[string]broker.ResolvedAttribute{}
			}
			a.values[id][r.AttributeKey] = r
		}
	}
	for _, o := range cfg.OpenAttributes {
		if a.open[o.EphemeralId] == nil {
			a.open[o.EphemeralId] = map[string]broker.OpenAttribute{}
		}
		a.open[o.EphemeralId][o.AttributeKey] = o
	}
}

// settled is a value the platform decided for the line rather than the
// catalogue's default, which the line carries as is.
func settled(r broker.ResolvedAttribute) bool {
	return r.ResolvedBy == nil || (*r.ResolvedBy != broker.ResolvedAttributeResolvedByDEFAULT &&
		*r.ResolvedBy != broker.ResolvedAttributeResolvedByCALLERINPUT)
}

func platform(r broker.ResolvedAttribute) string {
	by := "resolution"
	if r.ResolvedBy != nil {
		by = strings.ToLower(strings.ReplaceAll(string(*r.ResolvedBy), "_", " "))
	}
	return "the platform (" + by + ")"
}

// mandatoryHere reports whether the platform made key mandatory for the
// line although the catalogue does not, and its definition so.
func mandatoryHere(d broker.ProductAttributeDefinition, o broker.OpenAttribute, ok bool) (broker.ProductAttributeDefinition, bool) {
	if !ok || o.IsMandatory == nil || !*o.IsMandatory || (o.IsDisabled != nil && *o.IsDisabled) {
		return d, d.IsMandatory
	}
	d.IsMandatory = true
	if d.PermittedValues == nil && o.PermittedValues != nil {
		vals := make([]broker.SuppliedAttributeOption, 0, len(*o.PermittedValues))
		for _, v := range *o.PermittedValues {
			vals = append(vals, broker.SuppliedAttributeOption{Value: v})
		}
		d.PermittedValues = &vals
	}
	return d, true
}

// AddTopology adds to f a line for each member created with the product's
// line and each prerequisite the platform added, links every line as the
// answers state, and records the instances the platform reuses. Then each
// t.Use replaces the line of its product, and the lines only it needed,
// with a link to the instance. The product's line keeps its values; a
// placeholder of it the platform settled takes the platform's value.
//
// An error is a --use the topology cannot take.
func (f *File) AddTopology(t Topology) error {
	a := &answer{values: map[uuid.UUID]map[string]broker.ResolvedAttribute{}, open: map[uuid.UUID]map[string]broker.OpenAttribute{}}
	a.add(t.Configuration)
	var prereqs []broker.PrerequisiteProduct
	var added []broker.ResolvedProduct
	if prq := t.Prerequisites; prq != nil {
		prereqs = slices.Clone(prq.Prerequisites)
		if prq.AddedProducts != nil {
			a.add(prq.AddedProducts)
			added = prq.AddedProducts.Products
		}
	}
	f.settleRoot(a)

	// The lines: the members created with the product, the prerequisites
	// nearest first, then what the platform added with them.
	byID := map[uuid.UUID]broker.ResolvedProduct{}
	for _, p := range added {
		byID[p.EphemeralId] = p
	}
	for _, p := range members(t.Configuration, f.meta[0].id) {
		f.addLine(p, true, a, t.Products)
	}
	slices.SortStableFunc(prereqs, func(x, y broker.PrerequisiteProduct) int {
		return cmp.Compare(depth(x), depth(y))
	})
	for _, p := range prereqs {
		switch p.SatisfiedBy {
		case broker.PrerequisiteProductSatisfiedByINVENTORY, broker.PrerequisiteProductSatisfiedByPARTIAL:
			for _, in := range deref(p.ProductInstances) {
				f.reused = append(f.reused, Reuse{ProductKey: p.ProductKey, InstanceID: in.ProductInstanceId, By: "the platform"})
			}
		}
		for _, id := range deref(p.EphemeralIds) {
			if r, ok := byID[id]; ok && f.index(id) < 0 {
				f.addLine(r, false, a, t.Products)
			}
		}
	}
	for _, p := range added {
		if f.index(p.EphemeralId) < 0 && active(p) {
			f.addLine(p, !boolOr(p.IsFromRequest, true), a, t.Products)
		}
	}

	// The links, each on the line that holds it.
	var products []broker.ResolvedProduct
	if t.Configuration != nil {
		products = t.Configuration.Products
	}
	for _, p := range slices.Concat(products, added) {
		for _, e := range deref(p.Edges) {
			if e.Role == broker.PARENT || (e.Role == broker.NONE && e.Side == broker.LinkSideFROM) {
				f.link(p.EphemeralId, Link{Side: string(e.Side), CounterpartEphemeralID: e.CounterpartEphemeralId.String()})
			}
		}
	}
	for _, p := range prereqs {
		for _, dl := range deref(p.DependentLinks) {
			for _, id := range deref(p.EphemeralIds) {
				f.link(dl.DependentEphemeralId, Link{Side: string(dl.Side), CounterpartEphemeralID: id.String()})
			}
			for _, in := range deref(p.ProductInstances) {
				f.link(dl.DependentEphemeralId, Link{Side: string(dl.Side), CounterpartProductInstanceID: in.ProductInstanceId.String()})
			}
		}
	}

	keys := make([]string, 0, len(t.Use))
	for k := range t.Use {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := f.use(k, t.Use[k]); err != nil {
			return err
		}
	}
	if len(f.Products) > 1 {
		for i := range f.Products {
			f.Products[i].EphemeralID = f.meta[i].id.String()
		}
	}
	return nil
}

func depth(p broker.PrerequisiteProduct) int {
	if p.Depth == nil {
		return 0
	}
	return *p.Depth
}

func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// settleRoot gives the product's line the values the platform settled for
// its placeholders, and a placeholder for each attribute the platform made
// mandatory that the line lacks.
func (f *File) settleRoot(a *answer) {
	m := &f.meta[0]
	vals, open := a.values[m.id], a.open[m.id]
	line := &f.Products[0]
	for i, at := range line.Attributes {
		if r, ok := vals[at.Key]; ok && IsPlaceholder(at.Value) && settled(r) {
			line.Attributes[i].Value = r.Value
			m.filled[at.Key] = platform(r)
		}
	}
	var attrs Attrs
	for _, d := range m.detail.Attributes {
		o, ok := open[d.AttributeKey]
		if i := slices.IndexFunc(line.Attributes, func(at Attr) bool { return at.Key == d.AttributeKey }); i >= 0 {
			at := line.Attributes[i]
			// A placeholder the platform left open names what it may be.
			if def, must := mandatoryHere(d, o, ok); must && IsPlaceholder(at.Value) && len(permitted(def)) > 0 {
				at.Value = Placeholder(def)
				m.setDef(def)
			}
			attrs = append(attrs, at)
			continue
		}
		if def, must := mandatoryHere(d, o, ok); must {
			attrs = append(attrs, Attr{d.AttributeKey, Placeholder(def)})
			m.setDef(def)
		}
	}
	line.Attributes = attrs
}

func (m *lineMeta) setDef(d broker.ProductAttributeDefinition) {
	if m.defs == nil {
		m.defs = map[string]broker.ProductAttributeDefinition{}
	}
	m.defs[d.AttributeKey] = d
}

// index is the position of the line id in f, or -1.
func (f *File) index(id uuid.UUID) int {
	return slices.IndexFunc(f.meta, func(m lineMeta) bool { return m.id == id })
}

// addLine adds a CREATE line of p with its values: what the platform
// settled, then the placement, the name, the default, a placeholder; only
// mandatory attributes take the last four. Only the attributes the
// product's detail lists are written: the others are the platform's to
// fill, and a plan that supplies one is refused.
func (f *File) addLine(p broker.ResolvedProduct, member bool, a *answer, details map[string]*emma.ProductDetail) {
	d := details[p.ProductKey]
	if d == nil {
		d = &emma.ProductDetail{ProductKey: p.ProductKey}
	}
	m := lineMeta{id: p.EphemeralId, detail: d, filled: map[string]string{}, member: member}
	vals, open := a.values[p.EphemeralId], a.open[p.EphemeralId]
	placed := placement(TemplateInput{Location: f.loc, Connector: f.conn})
	var attrs Attrs
	for _, def := range d.Attributes {
		key := def.AttributeKey
		o, ok := open[key]
		def, must := mandatoryHere(def, o, ok)
		if must {
			m.setDef(def)
		}
		r, hasR := vals[key]
		switch v, from, isPlaced := placed(key); {
		case hasR && settled(r):
			attrs = append(attrs, Attr{key, r.Value})
			m.filled[key] = platform(r)
		case !must:
			continue
		case isPlaced:
			attrs = append(attrs, Attr{key, v})
			m.filled[key] = from
		case key == attrName && def.ValueType == "string":
			attrs = append(attrs, Attr{key, f.lineName(p.ProductKey)})
		case hasR:
			attrs = append(attrs, Attr{key, r.Value})
			m.filled[key] = "default"
		case def.DefaultValue != nil:
			attrs = append(attrs, Attr{key, def.DefaultValue})
			m.filled[key] = "default"
		default:
			attrs = append(attrs, Attr{key, Placeholder(def)})
		}
	}
	if attrs == nil {
		attrs = Attrs{}
	}
	line := Line{ProductKey: p.ProductKey, OperationType: string(broker.StageableOperationTypeCREATE), Attributes: attrs}
	if p.QuantityToCreate != nil && *p.QuantityToCreate > 1 {
		line.Quantity = *p.QuantityToCreate
	}
	f.Products = append(f.Products, line)
	f.meta = append(f.meta, m)
}

// lineName names a line of key: NAME-KEY, then NAME-KEY-2 for a second.
func (f *File) lineName(key string) string {
	n := 0
	for _, l := range f.Products[1:] {
		if l.ProductKey == key {
			n++
		}
	}
	if n == 0 {
		return f.Name + "-" + key
	}
	return fmt.Sprintf("%s-%s-%d", f.Name, key, n+1)
}

// link adds l to the line holder, once; a holder or counterpart line not
// in f is left out.
func (f *File) link(holder uuid.UUID, l Link) {
	i := f.index(holder)
	if i < 0 {
		return
	}
	if l.CounterpartEphemeralID != "" {
		j := f.index(uuid.MustParse(l.CounterpartEphemeralID))
		if j < 0 {
			return
		}
		// The platform may state one edge from both ends: an edge of the
		// child line (role PARENT) and a dependent link of the parent (role
		// CHILD). Stated twice, the plan is refused (ERR_VALIDATION).
		reverse := Link{Side: opposite(l.Side), CounterpartEphemeralID: holder.String()}
		if slices.Contains(f.Products[j].Links, reverse) {
			return
		}
	}
	if !slices.Contains(f.Products[i].Links, l) {
		f.Products[i].Links = append(f.Products[i].Links, l)
	}
}

// opposite is the other end's side of a link: FROM for TO, TO for FROM.
func opposite(side string) string {
	if side == string(broker.LinkSideFROM) {
		return string(broker.LinkSideTO)
	}
	return string(broker.LinkSideFROM)
}

// use replaces the line of product key with a link to instance: the lines
// linking to it link to the instance; the line, the lines it links to (the
// chain above it, which the instance already has) and the members created
// with any of them go; links to what went are dropped. Where the platform
// already reuses an instance of key, instance replaces it.
func (f *File) use(key string, instance uuid.UUID) error {
	var at []int
	for i, l := range f.Products[1:] {
		if l.ProductKey == key {
			at = append(at, i+1)
		}
	}
	switch {
	case len(at) == 0:
		return f.replaceReused(key, instance)
	case len(at) > 1:
		return fmt.Errorf("--use %s: the topology has %d lines of %s; reuse is for a product it has one line of", key, len(at), key)
	case f.meta[at[0]].member:
		return fmt.Errorf("--use %s: a %s is created with %s and cannot be reused", key, key, f.role(at[0])[len("created with "):])
	}
	gone := map[string]bool{f.meta[at[0]].id.String(): true}
	for grew := true; grew; {
		grew = false
		for i := 1; i < len(f.Products); i++ {
			if id := f.meta[i].id.String(); !gone[id] && f.goesWith(i, gone) {
				gone[id], grew = true, true
			}
		}
	}
	target := f.meta[at[0]].id.String()
	var products []Line
	var meta []lineMeta
	for i, l := range f.Products {
		if gone[f.meta[i].id.String()] {
			continue
		}
		var links []Link
		for _, k := range l.Links {
			switch {
			case k.CounterpartEphemeralID == target:
				links = append(links, Link{Side: k.Side, CounterpartProductInstanceID: instance.String()})
			case !gone[k.CounterpartEphemeralID]:
				links = append(links, k)
			}
		}
		l.Links = links
		products = append(products, l)
		meta = append(meta, f.meta[i])
	}
	f.Products, f.meta = products, meta
	f.reused = append(f.reused, Reuse{ProductKey: key, InstanceID: instance, By: "--use"})
	return nil
}

// goesWith reports whether line i goes with the gone lines: a member
// created with one of them, or a line one of them links to (the chain above
// it).
func (f *File) goesWith(i int, gone map[string]bool) bool {
	if f.meta[i].member {
		return slices.ContainsFunc(f.Products[i].Links, func(l Link) bool { return gone[l.CounterpartEphemeralID] })
	}
	id := f.meta[i].id.String()
	for j, l := range f.Products {
		if gone[f.meta[j].id.String()] && slices.ContainsFunc(l.Links, func(k Link) bool { return k.CounterpartEphemeralID == id }) {
			return true
		}
	}
	return false
}

// replaceReused points the links to the instance of key the platform chose
// at instance instead.
func (f *File) replaceReused(key string, instance uuid.UUID) error {
	var old []string
	for i, r := range f.reused {
		if r.ProductKey == key {
			old = append(old, r.InstanceID.String())
			f.reused[i] = Reuse{ProductKey: key, InstanceID: instance, By: "--use"}
		}
	}
	switch {
	case len(old) == 0:
		var keys []string
		for _, l := range f.Products[1:] {
			if !slices.Contains(keys, l.ProductKey) {
				keys = append(keys, l.ProductKey)
			}
		}
		if len(keys) == 0 {
			return fmt.Errorf("--use %s: %s needs no other product", key, f.Products[0].ProductKey)
		}
		return fmt.Errorf("--use %s: the topology has no line of %s; its lines: %s", key, key, strings.Join(keys, ", "))
	case len(old) > 1:
		return errors.New("--use " + key + ": the platform reuses several instances of " + key + "; edit their links in the file")
	}
	for i := range f.Products {
		for j, l := range f.Products[i].Links {
			if l.CounterpartProductInstanceID == old[0] {
				f.Products[i].Links[j].CounterpartProductInstanceID = instance.String()
			}
		}
	}
	return nil
}
