package planfile

// Copied from emma-cli-v3 internal/planfile/typed.go (origin/main 873f642).
// Adapted: numberText writes a float in plain digits (1e21 is
// "1000000000000000000000", not JSON's "1e+21") and a json.Number integer
// as written: a tool's plan arrives as JSON, read with json.Number
// (the server's plan argument, and [Request]), where the CLI's YAML scalar rule only yields numbers it
// read from short text.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// attrString is the catalogue's value type of a text attribute.
const attrString = "string"

// NumberLines are the productKeys of the lines of req whose attributes hold
// a number: the only lines [Stringify] can change, so the only products
// whose definitions are worth reading.
func NumberLines(req emma.PlanCheckRequest) []string {
	var keys []string
	for _, p := range req.Products {
		if p.Attributes == nil || slices.Contains(keys, p.ProductKey) {
			continue
		}
		for _, at := range *p.Attributes {
			if isNumber(at.Value) {
				keys = append(keys, p.ProductKey)
				break
			}
		}
	}
	return keys
}

// Stringify sends as text a number written for an attribute the catalogue
// types as a string, such as an SSH key id (customerKey=20940): the scalar
// rule reads 20940 as a number and the platform refuses a number there. The
// text is the number in plain digits ([numberText]). Lines whose product
// has no definition in defs are left as they are.
func Stringify(req *emma.PlanCheckRequest, defs map[string]*emma.ProductDetail) {
	for _, p := range req.Products {
		d := defs[p.ProductKey]
		if d == nil || p.Attributes == nil {
			continue
		}
		for j, at := range *p.Attributes {
			if !isNumber(at.Value) || !stringTyped(d, at.AttributeKey) {
				continue
			}
			(*p.Attributes)[j].Value = numberText(at.Value)
		}
	}
}

func stringTyped(d *emma.ProductDetail, key string) bool {
	for _, def := range d.Attributes {
		if def.AttributeKey == key {
			return def.ValueType == attrString
		}
	}
	return false
}

func isNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int64, int32, json.Number:
		return true
	}
	return false
}

// numberText is the number v in plain digits: an integer literal as
// written, every digit kept; any other number as the shortest decimal that
// reads back as it, never in exponent form. A literal too large for a
// float64 stays as written.
func numberText(v any) any {
	switch n := v.(type) {
	case json.Number:
		if !strings.ContainsAny(string(n), ".eE") {
			return string(n)
		}
		f, err := n.Float64()
		if err != nil {
			return string(n)
		}
		return strconv.FormatFloat(f, 'f', -1, 64)
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(n), 'f', -1, 32)
	}
	return fmt.Sprint(v) // an int: its digits
}
