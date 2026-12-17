package toolerr

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// deep is a result three levels deep: its leaf and its tags are below the
// cut.
type deep struct {
	Order *deepOrder  `json:"order" jsonschema:"the order"`
	Items []deepOrder `json:"items"`
	Count int         `json:"count"`
}

type deepOrder struct {
	ID     string            `json:"id"`
	Stage  string            `json:"stage" jsonschema:"the stage"`
	Price  *deepPrice        `json:"price,omitempty" jsonschema:"the price, absent when unknown"`
	Lines  []deepPrice       `json:"lines"`
	Tags   map[string]string `json:"tags"`
	Parent *deepPrice        `json:"parent,omitempty"`
}

type deepPrice struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// compact is the JSON of s.
func compact(t *testing.T, s *jsonschema.Schema) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestShallow_Depth(t *testing.T) {
	full, err := jsonschema.For[deep](nil)
	if err != nil {
		t.Fatal(err)
	}
	before := compact(t, full)
	s := Shallow(full)
	if compact(t, full) != before {
		t.Error("Shallow changed its argument")
	}

	// Level 1: the result's own properties, with their required.
	if !reflect.DeepEqual(s.Required, []string{"order", "items", "count"}) || len(s.Properties) != 3 {
		t.Errorf("level 1: %s", compact(t, s))
	}
	// Level 2: the properties of an object and of the items of an array,
	// with their nullability and descriptions.
	order := s.Properties["order"]
	if order.Description != "the order" || !reflect.DeepEqual(order.Types, []string{"null", "object"}) ||
		len(order.Properties) != 6 || len(order.Required) != 4 {
		t.Errorf("order: %s", compact(t, order))
	}
	item := s.Properties["items"].Items
	if item == nil || len(item.Properties) != 6 {
		t.Fatalf("items: %s", compact(t, s.Properties["items"]))
	}
	// Below level 2: a bare object or array that keeps nullability and the
	// description.
	for name, want := range map[string]string{
		"price":  `{"type":["null","object"],"description":"the price, absent when unknown"}`,
		"lines":  `{"type":["null","array"]}`,
		"tags":   `{"type":"object"}`,
		"parent": `{"type":["null","object"]}`,
		"stage":  `{"type":"string","description":"the stage"}`,
	} {
		if got := compact(t, order.Properties[name]); got != want {
			t.Errorf("order.%s: %s, want %s", name, got, want)
		}
		if got := compact(t, item.Properties[name]); got != want {
			t.Errorf("items[].%s: %s, want %s", name, got, want)
		}
	}
	// No constraint is left on an integer beyond its type.
	if got := compact(t, s.Properties["count"]); got != `{"type":"integer"}` {
		t.Errorf("count: %s", got)
	}

	// The full object still validates, and so does a value the full schema
	// refuses only below the cut.
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{
		`{"order":{"id":"a","stage":"DONE","lines":[{"amount":1,"currency":"EUR"}],"tags":{"k":"v"},
		  "price":{"amount":2,"currency":"EUR"},"parent":{"amount":3,"currency":"EUR"}},
		  "items":[],"count":1}`,
		`{"order":null,"items":null,"count":1}`,
		`{"order":{"id":"a","stage":"DONE","lines":[{"amount":"x"}],"tags":{"k":1}},"items":[],"count":1}`,
	} {
		var inst any
		if err := json.Unmarshal([]byte(v), &inst); err != nil {
			t.Fatal(err)
		}
		if err := rs.Validate(inst); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	// Level 2 is still checked.
	var inst any
	_ = json.Unmarshal([]byte(`{"order":{"id":1},"items":[],"count":1}`), &inst)
	if rs.Validate(inst) == nil {
		t.Error("a missing level-2 property validated")
	}
}

func TestShallow_Refs(t *testing.T) {
	stage := &jsonschema.Schema{Type: "string", Enum: []any{"DEPLOYING", "DONE"}}
	s := Shallow(&jsonschema.Schema{
		Type: "object",
		Defs: map[string]*jsonschema.Schema{
			"order": {Type: "object", Description: "an order", Properties: map[string]*jsonschema.Schema{
				"stage": {Ref: "#/$defs/stage", Description: "where it is"},
				"price": {Ref: "#/$defs/price"},
				"self":  {Ref: "#/$defs/order"},
			}, Required: []string{"stage"}},
			"stage": stage,
			"price": {Types: []string{"null", "object"}, Properties: map[string]*jsonschema.Schema{"amount": {Type: "number"}}},
			// A loop of references ends as the empty schema.
			"a": {Ref: "#/$defs/b"},
			"b": {Ref: "#/$defs/a"},
		},
		Properties: map[string]*jsonschema.Schema{
			"order":   {Ref: "#/$defs/order"},
			"kind":    {Type: "string", Enum: []any{"A", "B"}, Description: "the kind"},
			"loop":    {Ref: "#/$defs/a", Description: "a loop"},
			"remote":  {Ref: "https://example.com/x"},
			"missing": {Ref: "#/$defs/none"},
			"either":  {AnyOf: []*jsonschema.Schema{{Ref: "#/$defs/stage"}, {Type: "integer"}}},
		},
	})
	got := compact(t, s)
	if strings.Contains(got, "$ref") || strings.Contains(got, "$defs") {
		t.Errorf("references left: %s", got)
	}
	for name, want := range map[string]string{
		// Resolved, its own properties at level 2: the enum and the
		// description of the reference are kept, the price is cut to a
		// nullable object, the self-reference to an object.
		"order": `{"type":"object","properties":{` +
			`"price":{"type":["null","object"]},"self":{"type":"object","description":"an order"},` +
			`"stage":{"type":"string","description":"where it is","enum":["DEPLOYING","DONE"]}},` +
			`"description":"an order","required":["stage"]}`,
		"kind":    `{"type":"string","description":"the kind","enum":["A","B"]}`,
		"loop":    `{"description":"a loop"}`,
		"remote":  `{"description":"any JSON value"}`,
		"missing": `{"description":"any JSON value"}`,
		"either":  `{"anyOf":[{"type":"string","enum":["DEPLOYING","DONE"]},{"type":"integer"}]}`,
	} {
		if got := compact(t, s.Properties[name]); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if len(stage.Enum) != 2 || stage.Description != "" {
		t.Errorf("a $defs entry was changed: %+v", stage)
	}
	if Shallow(nil) != nil {
		t.Error("Shallow(nil) is not nil")
	}
}
