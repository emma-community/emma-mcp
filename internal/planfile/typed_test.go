package planfile

// Copied from emma-cli-v3 internal/planfile/typed_test.go (origin/main 873f642):
// TestStringify, TestNumberLines_None, TestFile_SetStringTyped.
// Adapted: the plan is a tool argument read by [Request], not a YAML file
// read by Load with --set, so its numbers are json.Number; the template's
// value is set with [File.SetRoot], not File.Set. Added: TestNumberText.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func typedRequest(t *testing.T, vm, net map[string]any) emma.PlanCheckRequest {
	t.Helper()
	req, err := Request(map[string]any{"name": "p", "products": []any{
		map[string]any{"productKey": "virtual-machine", "attributes": vm},
		map[string]any{"productKey": "network", "attributes": net},
	}}, uuid.New)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func attrValue(req emma.PlanCheckRequest, line int, key string) any {
	for _, at := range *req.Products[line].Attributes {
		if at.AttributeKey == key {
			return at.Value
		}
	}
	return nil
}

// TestStringify sends as text a number written for a string attribute, and
// leaves numbers of number attributes, attributes the definition lacks,
// strings, and lines of products without a definition as they are.
func TestStringify(t *testing.T) {
	req := typedRequest(t,
		map[string]any{"cpuCount": 2, "name": "vm", "customerKey": 20940, "ratio": 1.5, "label": "7"},
		map[string]any{"name": "net", "description": 42})
	if got := NumberLines(req); strings.Join(got, ",") != "virtual-machine,network" {
		t.Fatalf("NumberLines %v", got)
	}
	vm := &emma.ProductDetail{ProductKey: "virtual-machine", Attributes: []broker.ProductAttributeDefinition{
		{AttributeKey: "cpuCount", ValueType: "integer"},
		{AttributeKey: "customerKey", ValueType: "string"},
		{AttributeKey: "label", ValueType: "string"},
	}}
	Stringify(&req, map[string]*emma.ProductDetail{"virtual-machine": vm})
	for _, c := range []struct {
		line int
		key  string
		want any
	}{
		{0, "customerKey", "20940"},
		{0, "cpuCount", json.Number("2")},
		{0, "ratio", json.Number("1.5")},
		{0, "label", "7"},
		{1, "description", json.Number("42")},
	} {
		if got := attrValue(req, c.line, c.key); got != c.want {
			t.Errorf("products[%d].%s = %#v, want %#v", c.line, c.key, got, c.want)
		}
	}
}

// TestNumberLines_None reads no definition for a plan without numbers.
func TestNumberLines_None(t *testing.T) {
	req, err := Request(map[string]any{"name": "p", "products": []any{
		map[string]any{"productKey": "network", "attributes": map[string]any{"name": "net"}},
		map[string]any{"productKey": "subnet"},
	}}, uuid.New)
	if err != nil {
		t.Fatal(err)
	}
	if got := NumberLines(req); len(got) != 0 {
		t.Errorf("NumberLines %v", got)
	}
}

// TestFile_SetStringTyped: a template's number for a string attribute is
// set as the text, as plan check would send it.
func TestFile_SetStringTyped(t *testing.T) {
	f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", ID: uuid.New()})
	f.SetRoot("customerKey", 20940)
	f.SetRoot("cpuCount", 4)
	got := map[string]any{}
	for _, at := range f.Products[0].Attributes {
		got[at.Key] = at.Value
	}
	if got["customerKey"] != "20940" || got["cpuCount"] != 4 {
		t.Errorf("customerKey %#v, cpuCount %#v", got["customerKey"], got["cpuCount"])
	}
}

// TestNumberText: a number is written in plain digits, never in exponent
// form, and an integer literal keeps every digit, beyond what a float64
// holds.
func TestNumberText(t *testing.T) {
	for _, c := range []struct {
		in   any
		want any
	}{
		{20940, "20940"},
		{float64(20940), "20940"},
		{1e21, "1000000000000000000000"},
		{float32(1.5), "1.5"},
		{json.Number("12345678901234567890"), "12345678901234567890"},
		{json.Number("-7"), "-7"},
		{json.Number("1e+21"), "1000000000000000000000"},
		{json.Number("1.5"), "1.5"},
		{json.Number("1e999"), "1e999"},
	} {
		if got := numberText(c.in); got != c.want {
			t.Errorf("numberText(%#v) = %#v, want %#v", c.in, got, c.want)
		}
	}
}
