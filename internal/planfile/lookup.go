package planfile

// Copied from emma-cli-v3 internal/planfile/lookup.go (branch
// no-tickets/sdk-v0.4.0 cfea2f6). Left out: Given, SetRoot, Require and
// RequireOn, which the CLI gained after ec5c3bd; root.go writes them for
// the MCP server.

import (
	"slices"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// RootID is the ephemeralId of the product's line.
func (f *File) RootID() uuid.UUID { return f.meta[0].id }

// Value is the product line's value of key, when it has one that is not a
// placeholder.
func (f *File) Value(key string) (any, bool) {
	for _, at := range f.Products[0].Attributes {
		if at.Key == key && !IsPlaceholder(at.Value) {
			return at.Value, true
		}
	}
	return nil, false
}

// Unanswered reports whether the product line's key is a placeholder that
// names no value it could take: the platform neither settled it nor said
// what it may be.
func (f *File) Unanswered(key string) bool {
	for _, at := range f.Products[0].Attributes {
		if at.Key == key {
			return IsPlaceholder(at.Value) && len(permitted(f.meta[0].def(key))) == 0
		}
	}
	return false
}

// Fill sets key on every line where it is a placeholder to v, which came
// from from.
func (f *File) Fill(key string, v any, from string) {
	for i := range f.Products {
		for j, at := range f.Products[i].Attributes {
			if at.Key == key && IsPlaceholder(at.Value) {
				f.Products[i].Attributes[j].Value = v
				f.meta[i].filled[key] = from
			}
		}
	}
}

// Offer makes key's placeholder on every line where it is one name the
// values it may take.
func (f *File) Offer(key string, values []string) {
	opts := make([]broker.SuppliedAttributeOption, 0, len(values))
	for _, v := range values {
		opts = append(opts, broker.SuppliedAttributeOption{Value: v})
	}
	for i := range f.Products {
		for j, at := range f.Products[i].Attributes {
			if at.Key == key && IsPlaceholder(at.Value) {
				d := f.meta[i].def(key)
				d.PermittedValues = &opts
				f.meta[i].setDef(d)
				f.Products[i].Attributes[j].Value = Placeholder(d)
			}
		}
	}
}

// PriceLines are f's lines as a price request's: each line's values but
// its placeholders, and the lines and instances it links to as its
// parents.
func (f *File) PriceLines() []emma.PriceLine {
	out := make([]emma.PriceLine, 0, len(f.Products))
	for i, l := range f.Products {
		line := emma.PriceLine{EphemeralId: f.meta[i].id, ProductKey: l.ProductKey}
		var attrs []broker.ProductAttributeValue
		for _, at := range l.Attributes {
			if !IsPlaceholder(at.Value) {
				attrs = append(attrs, broker.ProductAttributeValue{AttributeKey: at.Key, Value: at.Value})
			}
		}
		if attrs != nil {
			line.Attributes = &attrs
		}
		// A quote names what a line is attached to in parents, and only its
		// configurations in links: the broker refuses a link to a line or an
		// instance there.
		var parents []broker.PriceRequestParent
		var configs []broker.PriceRequest_Products_Links_Item
		for _, k := range l.Links {
			switch {
			case k.CounterpartConfigurationID != "":
				configs = append(configs, k.priceLink())
			case k.CounterpartEphemeralID != "":
				id := uuid.MustParse(k.CounterpartEphemeralID)
				parents = append(parents, broker.PriceRequestParent{ParentEphemeralId: &id})
			case k.CounterpartProductInstanceID != "":
				id := uuid.MustParse(k.CounterpartProductInstanceID)
				parents = append(parents, broker.PriceRequestParent{ParentProductInstanceId: &id})
			}
		}
		if parents != nil {
			line.Parents = &parents
		}
		if configs != nil {
			line.Links = &configs
		}
		if l.Quantity > 1 {
			q := l.Quantity
			line.Quantity = &q
		}
		out = append(out, line)
	}
	return out
}

// priceLink is configuration link l as a quote line's link.
func (l Link) priceLink() broker.PriceRequest_Products_Links_Item {
	out := broker.PriceRequest_Products_Links_Item{
		Side:                       broker.LinkSide(l.Side),
		CounterpartConfigurationId: uuid.MustParse(l.CounterpartConfigurationID),
		Configuration:              l.Configuration,
		LinkAttributes:             l.LinkAttributes,
	}
	if l.CounterpartProductKey != "" {
		key := l.CounterpartProductKey
		out.CounterpartProductKey = &key
	}
	return out
}

// HasAttribute reports whether the product has the attribute key.
func HasAttribute(p *emma.ProductDetail, key string) bool {
	return slices.ContainsFunc(p.Attributes, func(d broker.ProductAttributeDefinition) bool { return d.AttributeKey == key })
}

// PermittedValues are the values the product's attribute key may take.
func PermittedValues(p *emma.ProductDetail, key string) []string {
	for _, d := range p.Attributes {
		if d.AttributeKey == key {
			return permitted(d)
		}
	}
	return nil
}
