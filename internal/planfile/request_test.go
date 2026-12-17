package planfile

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestRequest_Refusals: what the tools' input schema lets through but the
// CLI's reader refuses, and what the schema refuses first.
func TestRequest_Refusals(t *testing.T) {
	line := func() map[string]any { return map[string]any{"productKey": "network"} }
	for _, tc := range []struct {
		doc  map[string]any
		want string
	}{
		{map[string]any{"name": "n"}, "products must be a list of at least one product line"},
		{map[string]any{"name": "n", "products": []any{}}, "products must be a list"},
		{map[string]any{"name": "n", "products": []any{"x"}}, "products[0] is not an object"},
		{map[string]any{"name": "n", "products": []any{line()}, "Name": "x"}, `field "Name" must be written "name"`},
		{map[string]any{"name": "n", "products": []any{map[string]any{"productKey": "x", "ephemeralId": nil}}}, "products[0].ephemeralId is empty"},
		{map[string]any{"name": "n", "products": []any{map[string]any{"productKey": "x", "quantity": "two"}}}, "plan: json"},
		{map[string]any{"name": "n", "products": []any{map[string]any{"productKey": "x", "links": []any{map[string]any{"Side": "x"}}}}},
			`products[0].links[0]: field "Side" must be written "side"`},
	} {
		if _, err := Request(tc.doc, uuid.New); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: error %v, want %q", tc.doc, err, tc.want)
		}
	}
}

// TestRequest: attribute maps become sorted lists, operationAttributes
// too; a line gets an ephemeralId and CREATE; PlanRequest keeps the lines.
func TestRequest(t *testing.T) {
	id := uuid.New()
	req, err := Request(map[string]any{"name": "n", "description": "d", "products": []any{map[string]any{
		"productKey": "virtual-machine", "attributes": map[string]any{"b": 1, "a": "x"},
		"operationAttributes": map[string]any{"z": true},
	}}}, func() uuid.UUID { return id })
	if err != nil {
		t.Fatal(err)
	}
	l := req.Products[0]
	if l.EphemeralId != id || string(*l.OperationType) != "CREATE" || len(*l.Attributes) != 2 || (*l.Attributes)[0].AttributeKey != "a" ||
		l.OperationAttributes == nil || len(*l.OperationAttributes) != 1 {
		t.Errorf("line %+v", l)
	}
	pr := PlanRequest(req)
	if pr.Name != "n" || *pr.Description != "d" || len(*pr.Products) != 1 {
		t.Errorf("plan request %+v", pr)
	}
}
