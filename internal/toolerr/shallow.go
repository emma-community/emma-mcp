package toolerr

import (
	"reflect"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Levels is how many levels of properties a [Shallow] schema describes: the
// result's own properties, and the properties of those that are objects or
// arrays of objects.
const Levels = 2

// Shallow returns the schema a tool lists for its result out: the first
// [Levels] levels of properties with their type, format, description, enum
// and required, every node below them a bare {"type": "object"} or
// {"type": "array"} that keeps its nullability and description. A $ref is
// resolved against the $defs of out before the cut, and the result has no
// $defs: every reference it keeps is inlined.
//
// Shallow only drops constraints (deeper properties, items, ranges,
// patterns, additionalProperties), so a value valid against out is valid
// against the result: structuredContent stays the full SDK object while
// tools/list stays small. out is not
// changed.
func Shallow(out *jsonschema.Schema) *jsonschema.Schema {
	if out == nil {
		return nil
	}
	return shallow(out, out.Defs, Levels)
}

// shallow returns s with levels more levels of properties below it.
func shallow(s *jsonschema.Schema, defs map[string]*jsonschema.Schema, levels int) *jsonschema.Schema {
	s = resolve(s, defs)
	t := &jsonschema.Schema{
		Type:        s.Type,
		Types:       append([]string(nil), s.Types...),
		Description: s.Description,
		Format:      s.Format,
		Enum:        append([]any(nil), s.Enum...),
		Const:       s.Const,
	}
	if levels == 0 {
		// A deep object or array keeps no inner schema.
		if isA(s, "object") || isA(s, "array") {
			t.Format, t.Enum, t.Const = "", nil, nil
		}
		return t
	}
	if len(s.Properties) > 0 {
		t.Properties = make(map[string]*jsonschema.Schema, len(s.Properties))
		for name, p := range s.Properties {
			t.Properties[name] = shallow(p, defs, levels-1)
		}
		t.Required = append([]string(nil), s.Required...)
		t.PropertyOrder = append([]string(nil), s.PropertyOrder...)
	}
	// A map's values are one more level, as properties are.
	if ap := s.AdditionalProperties; ap != nil && !isFalse(ap) {
		t.AdditionalProperties = shallow(ap, defs, levels-1)
	}
	// The items of an array are at the array's own level.
	if s.Items != nil {
		t.Items = shallow(s.Items, defs, levels)
	}
	t.AnyOf = branches(s.AnyOf, defs, levels)
	t.OneOf = branches(s.OneOf, defs, levels)
	t.AllOf = branches(s.AllOf, defs, levels)
	return t
}

// branches returns the shallow schemas of the branches bs.
func branches(bs []*jsonschema.Schema, defs map[string]*jsonschema.Schema, levels int) []*jsonschema.Schema {
	if len(bs) == 0 {
		return nil
	}
	out := make([]*jsonschema.Schema, len(bs))
	for i, b := range bs {
		out[i] = shallow(b, defs, levels)
	}
	return out
}

// resolve follows the local references of s ("#/$defs/name") through
// defs, at most as many times as there are defs; an unknown or non-local
// reference becomes a schema that allows any value.
func resolve(s *jsonschema.Schema, defs map[string]*jsonschema.Schema) *jsonschema.Schema {
	for range len(defs) + 1 {
		if s.Ref == "" {
			return s
		}
		name, ok := strings.CutPrefix(s.Ref, "#/$defs/")
		d := defs[name]
		if !ok || d == nil {
			return anyValue(s.Description)
		}
		if s.Description != "" && d.Description == "" {
			c := *d
			c.Description = s.Description
			d = &c
		}
		s = d
	}
	return anyValue(s.Description)
}

// anyValue is the schema of any JSON value: no keyword but its
// description, never the bare true, which the MCP Inspector reports as not
// portable.
func anyValue(description string) *jsonschema.Schema {
	if description == "" {
		description = "any JSON value"
	}
	return &jsonschema.Schema{Description: description}
}

// isA reports whether s allows values of type typ.
func isA(s *jsonschema.Schema, typ string) bool {
	return s.Type == typ || slices.Contains(s.Types, typ)
}

// isFalse reports whether s is the schema false, which allows nothing
// (jsonschema writes it as {"not": {}}).
func isFalse(s *jsonschema.Schema) bool {
	return s.Not != nil && reflect.DeepEqual(*s.Not, jsonschema.Schema{})
}
