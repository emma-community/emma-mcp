package planfile

// Copied from emma-cli-v3 internal/planfile/planfile_test.go (origin/main ec5c3bd),
// without what tests code this package left out (the commented YAML,
// reading and --set-editing plan files).

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func TestIsPlaceholder(t *testing.T) {
	for v, want := range map[any]bool{"<required: string>": true, "<required>": true, "<required": false, "required>": false, 4: false} {
		if IsPlaceholder(v) != want {
			t.Errorf("%v: want %v", v, want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func vmProduct() *emma.ProductDetail {
	opts := []broker.SuppliedAttributeOption{{Value: "A"}, {Value: "B"}}
	return &emma.ProductDetail{
		ProductKey: "virtual-machine", Name: "Virtual Machine", Description: ptr("A machine."),
		Attributes: []broker.ProductAttributeDefinition{
			{AttributeKey: "connectorName", ValueType: "string", IsMandatory: true},
			{AttributeKey: "dataCenterName", ValueType: "string", IsMandatory: true},
			{AttributeKey: "locationId", ValueType: "string"},
			{AttributeKey: "name", ValueType: "string", IsMandatory: true, MaxLength: ptr(255), DisplayName: ptr("Name"), Description: ptr("The name.")},
			{AttributeKey: "cpuType", ValueType: "string", IsMandatory: true, PermittedValues: &opts, IsPriceDefining: ptr(true)},
			{AttributeKey: "cpuCount", ValueType: "integer", IsMandatory: true, ValueMin: ptr(1.0), ValueMax: ptr(8.0)},
			{AttributeKey: "ramSizeMb", ValueType: "integer", IsMandatory: true, ValueMin: ptr(512.0)},
			{AttributeKey: "diskGb", ValueType: "integer", ValueMax: ptr(100.0)},
			{AttributeKey: "templateId", ValueType: "integer"},
			{AttributeKey: "driverProfile", ValueType: "string", DefaultValue: "NONE"},
			{AttributeKey: "spot", ValueType: "boolean", IsMandatory: true, DefaultValue: false},
			{AttributeKey: "blob", ValueType: "custom"},
		},
	}
}

func TestTemplate(t *testing.T) {
	loc := &emma.Location{ProviderCode: "AWS", Code: "eu-west-3", Id: uuid.MustParse("00000000-0000-4000-8000-0000000000dd")}
	tpl := &emma.Template{TemplateId: 36, DriverProfile: "NONE", Name: ptr("Debian 11")}
	f := Template(TemplateInput{Product: vmProduct(), Name: "vm1", Location: loc, Template: tpl})
	got, _ := marshal(f)
	want := `{"name":"vm1","products":[{"productKey":"virtual-machine","operationType":"CREATE","attributes":{` +
		`"connectorName":"aws","dataCenterName":"eu-west-3","locationId":"00000000-0000-4000-8000-0000000000dd","name":"vm1",` +
		`"cpuType":"<required: string, one of A|B>","cpuCount":"<required: integer>","ramSizeMb":"<required: integer>",` +
		`"templateId":36,"driverProfile":"NONE","spot":false}}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	empty := Template(TemplateInput{Product: &emma.ProductDetail{ProductKey: "x", Name: "X"}, Name: "x1"})
	if b, _ := json.Marshal(empty); !strings.Contains(string(b), `"attributes":{}`) {
		t.Errorf("no attributes: %s", b)
	}
}

func TestAttrs_MarshalError(t *testing.T) {
	if _, err := json.Marshal(Attrs{{Key: "f", Value: func() {}}}); err == nil {
		t.Error("unencodable value accepted")
	}
}

func TestHasTemplate(t *testing.T) {
	if !HasTemplate(vmProduct()) || HasTemplate(&emma.ProductDetail{}) {
		t.Error("HasTemplate")
	}
}

func TestPlaceholder(t *testing.T) {
	many := make([]broker.SuppliedAttributeOption, 11)
	for i := range many {
		many[i] = broker.SuppliedAttributeOption{Value: i}
	}
	d := broker.ProductAttributeDefinition{AttributeKey: "k", ValueType: "integer", IsMandatory: true, PermittedValues: &many}
	if got := Placeholder(d); got != "<required: integer>" {
		t.Errorf("many values: %q", got)
	}
}

func TestSchema(t *testing.T) {
	s := Schema(vmProduct())
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["$schema"] != JSONSchemaDialect || m["type"] != "object" || m["additionalProperties"] != false ||
		m["title"] != "Virtual Machine (virtual-machine) attributes" || m["description"] != "A machine." {
		t.Errorf("schema %v", m)
	}
	if want := []any{"connectorName", "dataCenterName", "name", "cpuType", "cpuCount", "ramSizeMb", "spot"}; !reflect.DeepEqual(m["required"], want) {
		t.Errorf("required %v", m["required"])
	}
	props := m["properties"].(map[string]any)
	name := props["name"].(map[string]any)
	if name["type"] != "string" || name["title"] != "Name" || name["description"] != "The name." || name["maxLength"] != 255.0 {
		t.Errorf("name %v", name)
	}
	cpu := props["cpuType"].(map[string]any)
	if !reflect.DeepEqual(cpu["enum"], []any{"A", "B"}) || cpu["x-emma-price-defining"] != true {
		t.Errorf("cpuType %v", cpu)
	}
	if c := props["cpuCount"].(map[string]any); c["minimum"] != 1.0 || c["maximum"] != 8.0 || c["type"] != "integer" {
		t.Errorf("cpuCount %v", c)
	}
	if sp := props["spot"].(map[string]any); sp["default"] != false || sp["type"] != "boolean" {
		t.Errorf("spot %v", sp)
	}
	if _, ok := props["blob"].(map[string]any)["type"]; ok {
		t.Error("unknown value type got a type")
	}
	if s := Schema(&emma.ProductDetail{ProductKey: "x", Name: "X"}); s.Description != "" || len(s.Required) != 0 {
		t.Errorf("empty %+v", s)
	}
}

// TestTemplate_Connector: a connector the platform named wins over the
// lower-cased provider code, on the product's line and the lines the
// topology adds. Copied from emma-cli-v3 internal/planfile/typed_test.go
// (origin/main 873f642).
func TestTemplate_Connector(t *testing.T) {
	loc := &emma.Location{ProviderCode: "DO", Code: "ams3", Id: uuid.New()}
	for conn, want := range map[string]string{"digitalocean": "digitalocean", "": "do"} {
		f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", ID: uuid.New(),
			Location: loc, Connector: conn})
		if got, _ := f.Value("connectorName"); got != want {
			t.Errorf("Connector %q: connectorName %v, want %s", conn, got, want)
		}
		if got, _, _ := placement(TemplateInput{Location: f.loc, Connector: f.conn})("connectorName"); got != want {
			t.Errorf("Connector %q: topology placement %v, want %s", conn, got, want)
		}
	}
}
