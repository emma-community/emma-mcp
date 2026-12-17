package planfile

// Copied from emma-cli-v3 internal/planfile/schema.go (origin/main ec5c3bd).
// Unchanged.

import (
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// JSONSchemaDialect is the JSON Schema version [Schema] writes.
const JSONSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// JSONSchema is the JSON Schema of one product's attributes: the object a
// plan file line holds under attributes.
type JSONSchema struct {
	Schema               string              `json:"$schema"`
	Title                string              `json:"title"`
	Description          string              `json:"description,omitempty"`
	Type                 string              `json:"type"`
	Properties           map[string]Property `json:"properties"`
	Required             []string            `json:"required"`
	AdditionalProperties bool                `json:"additionalProperties"`
}

// Property is the schema of one attribute. XPriceDefining marks an attribute
// whose value changes the price.
type Property struct {
	Type           string   `json:"type,omitempty"`
	Title          string   `json:"title,omitempty"`
	Description    string   `json:"description,omitempty"`
	Default        any      `json:"default,omitempty"`
	Enum           []any    `json:"enum,omitempty"`
	Minimum        *float64 `json:"minimum,omitempty"`
	Maximum        *float64 `json:"maximum,omitempty"`
	MaxLength      *int     `json:"maxLength,omitempty"`
	XPriceDefining bool     `json:"x-emma-price-defining,omitempty"`
}

// jsonTypes maps the catalogue's valueType to a JSON Schema type; a value
// type not listed gets no type, so any value validates.
var jsonTypes = map[string]string{
	"string":  "string",
	"integer": "integer",
	"number":  "number",
	"decimal": "number",
	"boolean": "boolean",
	"list":    "array",
	"object":  "object",
	"map":     "object",
}

// Schema builds the JSON Schema of p's attributes from their definitions:
// type, title, description, default, permitted values (enum), range,
// maximum length, and the mandatory ones as required.
func Schema(p *emma.ProductDetail) JSONSchema {
	s := JSONSchema{
		Schema: JSONSchemaDialect, Title: p.Name + " (" + p.ProductKey + ") attributes", Type: "object",
		Properties: map[string]Property{}, Required: []string{},
	}
	if p.Description != nil {
		s.Description = *p.Description
	}
	for _, d := range p.Attributes {
		s.Properties[d.AttributeKey] = property(d)
		if d.IsMandatory {
			s.Required = append(s.Required, d.AttributeKey)
		}
	}
	return s
}

func property(d broker.ProductAttributeDefinition) Property {
	p := Property{
		Type: jsonTypes[d.ValueType], Default: d.DefaultValue,
		Minimum: d.ValueMin, Maximum: d.ValueMax, MaxLength: d.MaxLength,
		XPriceDefining: d.IsPriceDefining != nil && *d.IsPriceDefining,
	}
	if d.DisplayName != nil {
		p.Title = *d.DisplayName
	}
	if d.Description != nil {
		p.Description = *d.Description
	}
	if d.PermittedValues != nil {
		for _, o := range *d.PermittedValues {
			p.Enum = append(p.Enum, o.Value)
		}
	}
	return p
}
