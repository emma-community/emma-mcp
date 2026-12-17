package planfile

// Copied from emma-cli-v3 internal/planfile/template.go (branch
// no-tickets/sdk-v0.4.0 cfea2f6).
// Left out: the commented YAML (Commented, head, topologyHead, linkComment,
// ref, mapValue, blockStyle), Describe, Constraints and needsPlacement.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Placement attributes: the product attributes a chosen location and OS
// template fill in. connectorName takes the connector the platform named
// (TemplateInput.Connector), else the provider code lower-cased ("aws"),
// which is how the catalogue names most providers' connector.
const (
	attrConnector     = "connectorName"
	attrDataCenter    = "dataCenterName"
	attrLocationID    = "locationId"
	attrTemplateID    = "templateId"
	attrDriverProfile = "driverProfile"
	attrName          = "name"
)

// TemplateInput is what a starter plan file is built from.
type TemplateInput struct {
	// Product is the product's detail, with its attribute definitions.
	Product *emma.ProductDetail
	// Name names the plan and, when the product has a name attribute, the
	// product instance.
	Name string
	// Location, when set, fills the placement attributes.
	Location *emma.Location
	// Connector, when set, is the connectorName the platform orders
	// Location's provider through (`emma provider accounts`); else the
	// provider code, lower-cased.
	Connector string
	// Template, when set, fills templateId and driverProfile.
	Template *emma.Template
	// ID is the ephemeralId of the product's line, which the platform's
	// resolutions and the other lines' links name it by.
	ID uuid.UUID
}

// File is a starter plan file: a CREATE line of one product, its attributes
// in the product's order, and, once [File.AddTopology] ran, a line for each
// product the platform says it needs, linked to the lines they belong to.
type File struct {
	Name     string `json:"name"`
	Products []Line `json:"products"`

	product *emma.ProductDetail
	// meta describes Products[i]; reused are the instances lines link to
	// instead of creating them.
	meta   []lineMeta
	reused []Reuse
	loc    *emma.Location
	conn   string
}

// Line is one product line of a starter plan file. A one-line file leaves
// out the ephemeralId, which plan check mints.
type Line struct {
	ProductKey    string `json:"productKey"`
	OperationType string `json:"operationType"`
	EphemeralID   string `json:"ephemeralId,omitempty"`
	Quantity      int    `json:"quantity,omitempty"`
	Links         []Link `json:"links,omitempty"`
	Attributes    Attrs  `json:"attributes"`
}

// Link is one link of a [Line] to another line (counterpartEphemeralId) or
// to a running instance (counterpartProductInstanceId), named from the
// line's side of the relationship as the platform states it.
//
// A configuration link (a Kubernetes cluster's node group) names no line and
// no instance: it carries the configuration's own id
// (counterpartConfigurationId), the configured product
// (counterpartProductKey), its values (configuration) and the
// relationship's own attributes (linkAttributes), as the broker's LinkRef
// does, on the FROM side. Every field of it is left out when unset, so a
// file without one reads and writes as before.
type Link struct {
	Side                         string `json:"side"`
	CounterpartEphemeralID       string `json:"counterpartEphemeralId,omitempty"`
	CounterpartProductInstanceID string `json:"counterpartProductInstanceId,omitempty"`
	CounterpartConfigurationID   string `json:"counterpartConfigurationId,omitempty"`
	CounterpartProductKey        string `json:"counterpartProductKey,omitempty"`
	// Configuration and LinkAttributes are pointers, as in the SDK, so a
	// Link stays comparable.
	Configuration  *broker.LinkConfiguration `json:"configuration,omitempty"`
	LinkAttributes *map[string]any           `json:"linkAttributes,omitempty"`
}

// lineMeta is what the commented output says about a line.
type lineMeta struct {
	id     uuid.UUID
	detail *emma.ProductDetail
	filled map[string]string // attribute key → where its value came from
	// defs are definitions the line's comments use instead of the
	// product's: the attributes the platform made mandatory here.
	defs   map[string]broker.ProductAttributeDefinition
	member bool // created with the line it links to
}

// Reuse is a running instance the plan links to instead of creating it.
type Reuse struct {
	ProductKey string
	InstanceID uuid.UUID
	// By is who chose it: "--use" or "the platform".
	By string
}

// Attr is one attribute value of a [Line].
type Attr struct {
	Key   string
	Value any
}

// Attrs are attribute values in order; they encode as a JSON object in that
// order.
type Attrs []Attr

// MarshalJSON writes the attributes as one object, keys in order.
func (a Attrs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, at := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshal(at.Key)
		if err != nil {
			return nil, err
		}
		v, err := marshal(at.Value)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshal is json.Marshal without HTML escaping, so a placeholder stays
// "<required: …>" in the file a person edits.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Template builds a starter plan file for in.Product. It holds the
// product's mandatory attributes and the ones the location and template
// fill. Each value is, in this order of preference: the location or
// template's (placement), in.Name (the name attribute), the attribute's
// default, or a "<required: …>" placeholder that [Request] refuses to send.
// Optional attributes are left out.
func Template(in TemplateInput) *File {
	filled := map[string]string{}
	f := &File{Name: in.Name, product: in.Product, loc: in.Location, conn: in.Connector,
		meta: []lineMeta{{id: in.ID, detail: in.Product, filled: filled}}}
	placed := placement(in)
	var attrs Attrs
	for _, d := range in.Product.Attributes {
		switch v, from, ok := placed(d.AttributeKey); {
		case ok:
			attrs = append(attrs, Attr{d.AttributeKey, v})
			filled[d.AttributeKey] = from
		case !d.IsMandatory:
			continue
		case d.AttributeKey == attrName && d.ValueType == "string":
			attrs = append(attrs, Attr{d.AttributeKey, in.Name})
		case d.DefaultValue != nil:
			attrs = append(attrs, Attr{d.AttributeKey, d.DefaultValue})
			filled[d.AttributeKey] = "default"
		default:
			attrs = append(attrs, Attr{d.AttributeKey, Placeholder(d)})
		}
	}
	if attrs == nil {
		attrs = Attrs{}
	}
	f.Products = []Line{{ProductKey: in.Product.ProductKey, OperationType: string(broker.StageableOperationTypeCREATE), Attributes: attrs}}
	return f
}

// placement returns the value the chosen location and template give an
// attribute, and where it came from.
func placement(in TemplateInput) func(key string) (any, string, bool) {
	vals := map[string]any{}
	from := map[string]string{}
	if l := in.Location; l != nil {
		where := "--location " + l.ProviderCode + "/" + l.Code
		conn := in.Connector
		if conn == "" {
			conn = strings.ToLower(l.ProviderCode)
		}
		vals[attrConnector], vals[attrDataCenter], vals[attrLocationID] = conn, l.Code, l.Id.String()
		from[attrConnector], from[attrDataCenter], from[attrLocationID] = where, where, where
	}
	if t := in.Template; t != nil {
		where := fmt.Sprintf("--template %d", t.TemplateId)
		if t.Name != nil {
			where += " (" + *t.Name + ")"
		}
		vals[attrTemplateID], vals[attrDriverProfile] = t.TemplateId, t.DriverProfile
		from[attrTemplateID], from[attrDriverProfile] = where, where
	}
	return func(key string) (any, string, bool) {
		v, ok := vals[key]
		return v, from[key], ok
	}
}

// HasTemplate reports whether p takes an OS template.
func HasTemplate(p *emma.ProductDetail) bool {
	for _, d := range p.Attributes {
		if d.AttributeKey == attrTemplateID {
			return true
		}
	}
	return false
}

// Placeholder is the value a template leaves for a mandatory attribute it
// cannot fill: "<required: TYPE>", with the permitted values when there are
// a few.
func Placeholder(d broker.ProductAttributeDefinition) string {
	s := placeholderPrefix + ": " + d.ValueType
	if vals := permitted(d); len(vals) > 0 && len(vals) <= 10 {
		s += ", one of " + strings.Join(vals, "|")
	}
	return s + ">"
}

func permitted(d broker.ProductAttributeDefinition) []string {
	if d.PermittedValues == nil {
		return nil
	}
	out := make([]string, 0, len(*d.PermittedValues))
	for _, o := range *d.PermittedValues {
		out = append(out, fmt.Sprint(o.Value))
	}
	return out
}

// def is the definition of key the line's values are read against.
func (m lineMeta) def(key string) broker.ProductAttributeDefinition {
	if d, ok := m.defs[key]; ok {
		return d
	}
	for _, d := range m.detail.Attributes {
		if d.AttributeKey == key {
			return d
		}
	}
	return broker.ProductAttributeDefinition{AttributeKey: key, ValueType: "value"}
}

// has reports whether a holds key.
func (a Attrs) has(key string) bool {
	for _, at := range a {
		if at.Key == key {
			return true
		}
	}
	return false
}

// role says what line i is for.
func (f *File) role(i int) string {
	if i == 0 {
		return "the product asked for"
	}
	id := f.meta[i].id.String()
	var refs []string
	if f.meta[i].member {
		for _, l := range f.Products[i].Links {
			for j, m := range f.meta {
				if m.id.String() == l.CounterpartEphemeralID {
					refs = append(refs, fmt.Sprintf("products[%d]", j))
				}
			}
		}
		return "created with " + strings.Join(refs, ", ")
	}
	for j, l := range f.Products {
		for _, k := range l.Links {
			if k.CounterpartEphemeralID == id && !f.meta[j].member {
				refs = append(refs, fmt.Sprintf("products[%d]", j))
			}
		}
	}
	if len(refs) == 0 {
		return "added by the platform"
	}
	return "needed by " + strings.Join(refs, ", ")
}
