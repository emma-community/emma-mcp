package planfile

// Copied from emma-cli-v3 internal/planfile/topology_test.go (origin/main 873f642),
// without what tests code this package left out (the commented YAML,
// reading and --set-editing plan files).

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-mcp/internal/testutil"
)

// rootID is the machine's line in the recorded resolutions.
var rootID = uuid.MustParse("00000000-0000-4000-8000-0000000e0001")

func fixture[T any](t *testing.T, name string) *T {
	t.Helper()
	var v T
	if err := json.Unmarshal(testutil.Fixture(name), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// recorded is the template of the recorded machine with the recorded
// answers: the machine and its volume, then its prerequisites.
func recorded(t *testing.T, prq string) (*File, Topology) {
	t.Helper()
	loc := &emma.Location{ProviderCode: "AWS", Code: "af-south-1", Id: uuid.MustParse("00000000-0000-4000-8000-000000000100")}
	f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", Location: loc, ID: rootID})
	top := Topology{
		Configuration: fixture[emma.Configuration](t, "configuration-resolution-vm.json"),
		Prerequisites: fixture[emma.Prerequisites](t, prq),
		Products:      map[string]*emma.ProductDetail{},
	}
	for _, k := range ProductKeys(top.Configuration, top.Prerequisites) {
		if k != "virtual-machine" {
			top.Products[k] = fixture[emma.ProductDetail](t, "product-"+k+".json")
		}
	}
	return f, top
}

// shape is each line as "KEY[links → KEY]" with its open attributes.
func shape(f *File) string {
	keyOf := map[string]string{}
	for i, m := range f.meta {
		keyOf[m.id.String()] = f.Products[i].ProductKey
	}
	var out []string
	for _, l := range f.Products {
		var links []string
		for _, k := range l.Links {
			to := keyOf[k.CounterpartEphemeralID]
			if k.CounterpartProductInstanceID != "" {
				to = "instance " + k.CounterpartProductInstanceID[len(k.CounterpartProductInstanceID)-3:]
			}
			links = append(links, k.Side+" "+to)
		}
		out = append(out, l.ProductKey+"["+strings.Join(links, ", ")+"]")
	}
	return strings.Join(out, " ")
}

func TestTopology_Recorded(t *testing.T) {
	f, top := recorded(t, "prerequisite-resolution-vm.json")
	// What the resolutions are asked: the machine's known values, fixed;
	// then the machine and the volume created with it.
	creq := f.ConfigurationRequest()
	if len(creq.Products) != 1 || creq.Products[0].EphemeralId != rootID || creq.Attributes == nil {
		t.Fatalf("configuration request %+v", creq)
	}
	for _, a := range *creq.Attributes {
		if IsPlaceholder(a.Value) || a.Mode != broker.FIXED {
			t.Errorf("sent %+v", a)
		}
	}
	preq := f.PrerequisiteRequest(top.Configuration)
	if len(preq.Products) != 2 || preq.Products[1].ProductKey != "volume" || preq.Products[1].Attributes == nil {
		t.Fatalf("prerequisite request %+v", preq)
	}
	if got := ProductKeys(top.Configuration, top.Prerequisites); fmt.Sprint(got) !=
		"[network security-group sg-rule-emma-management subnet subnetwork virtual-machine volume]" {
		t.Errorf("keys %v", got)
	}

	if err := f.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	want := "virtual-machine[FROM security-group, FROM subnet] volume[TO virtual-machine] security-group[] " +
		"subnet[TO network, FROM subnetwork] subnetwork[TO network] network[] sg-rule-emma-management[TO security-group]"
	if got := shape(f); got != want {
		t.Errorf("lines\n got %s\nwant %s", got, want)
	}
	vm := f.Products[0].Attributes
	if i := indexOf(vm, "providerAccountId"); i < 0 || IsPlaceholder(vm[i].Value) || f.meta[0].filled["providerAccountId"] != "the platform (derived)" {
		t.Errorf("the platform's account was not taken: %v", vm)
	}
	sub := f.Products[3]
	if sub.Attributes[indexOf(sub.Attributes, "name")].Value != "web-subnet" || !IsPlaceholder(sub.Attributes[indexOf(sub.Attributes, "cidr")].Value) {
		t.Errorf("subnet %v", sub.Attributes)
	}
	// subnetwork's dataCenterName is mandatory only by the platform; the location fills it.
	if snw := f.Products[4]; snw.Attributes[indexOf(snw.Attributes, "dataCenterName")].Value != "af-south-1" ||
		!f.meta[4].def("dataCenterName").IsMandatory {
		t.Errorf("subnetwork %v", snw.Attributes)
	}
}

func indexOf(a Attrs, key string) int {
	for i, at := range a {
		if at.Key == key {
			return i
		}
	}
	return -1
}

func TestTopology_Use(t *testing.T) {
	inst := uuid.MustParse("00000000-0000-4000-8000-0000000009aa")
	for _, tc := range []struct {
		use  string
		want string
	}{
		{"subnet", "virtual-machine[FROM security-group, FROM instance 9aa] volume[TO virtual-machine] security-group[] " +
			"sg-rule-emma-management[TO security-group]"},
		{"subnetwork", "virtual-machine[FROM security-group, FROM subnet] volume[TO virtual-machine] security-group[] " +
			"subnet[FROM instance 9aa] sg-rule-emma-management[TO security-group]"},
		{"network", "virtual-machine[FROM security-group, FROM subnet] volume[TO virtual-machine] security-group[] " +
			"subnet[TO instance 9aa, FROM subnetwork] subnetwork[TO instance 9aa] sg-rule-emma-management[TO security-group]"},
		{"security-group", "virtual-machine[FROM instance 9aa, FROM subnet] volume[TO virtual-machine] " +
			"subnet[TO network, FROM subnetwork] subnetwork[TO network] network[]"},
	} {
		f, top := recorded(t, "prerequisite-resolution-vm.json")
		top.Use = map[string]uuid.UUID{tc.use: inst}
		if err := f.AddTopology(top); err != nil {
			t.Fatal(err)
		}
		if got := shape(f); got != tc.want {
			t.Errorf("--use %s\n got %s\nwant %s", tc.use, got, tc.want)
		}
	}
	for use, want := range map[string]string{
		"volume": "--use volume: a volume is created with products[0] and cannot be reused",
		"vpn":    "--use vpn: the topology has no line of vpn; its lines: volume, security-group, subnet, subnetwork, network, sg-rule-emma-management",
	} {
		f, top := recorded(t, "prerequisite-resolution-vm.json")
		top.Use = map[string]uuid.UUID{use: inst}
		if err := f.AddTopology(top); err == nil || err.Error() != want {
			t.Errorf("--use %s: %v", use, err)
		}
	}
}

func TestTopology_PlatformReuse(t *testing.T) {
	f, top := recorded(t, "prerequisite-resolution-vm-inventory.json")
	if err := f.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	want := "virtual-machine[FROM security-group, FROM instance 7f0] volume[TO virtual-machine] security-group[] sg-rule-emma-management[TO security-group]"
	if got := shape(f); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// --use replaces the platform's choice.
	f, top = recorded(t, "prerequisite-resolution-vm-inventory.json")
	top.Use = map[string]uuid.UUID{"subnet": uuid.MustParse("00000000-0000-4000-8000-0000000009aa")}
	if err := f.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	if got := shape(f); !strings.Contains(got, "FROM instance 9aa") || len(f.reused) != 1 || f.reused[0].By != "--use" {
		t.Errorf("got %s %+v", got, f.reused)
	}
}

// line is a resolved product for a hand-made answer; each edge is
// "SIDE ROLE N", N the counterpart's hid.
func line(id int, key string, edges ...string) broker.ResolvedProduct {
	var es []map[string]any
	for _, e := range edges {
		var to int
		var side, role string
		_, _ = fmt.Sscanf(e, "%s %s %d", &side, &role, &to)
		es = append(es, map[string]any{"counterpartEphemeralId": hid(to), "edgeId": uuid.Nil, "role": role, "side": side})
	}
	var p broker.ResolvedProduct
	raw, _ := json.Marshal(map[string]any{"ephemeralId": hid(id), "productKey": key, "nodeVersionId": uuid.Nil, "edges": es})
	_ = json.Unmarshal(raw, &p)
	if es == nil {
		p.Edges = nil
	}
	return p
}

func hid(n int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-%012d", n)) }

func ptrOf[T any](v T) *T { return &v }

// TestTopology_Rules covers what the recorded answer does not: a NONE edge,
// a quantity, an inactive member, two lines of one product, a product
// without detail, a value resolved by no one, the permitted values of an
// attribute only the platform makes mandatory, PARTIAL and ORDER
// prerequisites.
func TestTopology_Rules(t *testing.T) {
	root := &emma.ProductDetail{ProductKey: "app", Name: "App", Attributes: []broker.ProductAttributeDefinition{
		{AttributeKey: "name", ValueType: "string", IsMandatory: true},
		{AttributeKey: "size", ValueType: "string"},
	}}
	f := Template(TemplateInput{Product: root, Name: "a", ID: hid(1)})
	if f.Known() == nil || f.PrerequisiteRequest(nil).Products[0].Attributes == nil {
		t.Error("known values not sent")
	}
	disk := line(2, "disk", "TO PARENT 1")
	disk.QuantityToCreate = ptrOf(2)
	off := line(3, "disk", "TO PARENT 1")
	off.QuantityRequired = ptrOf(0)
	cfg := &emma.Configuration{
		Products: []broker.ResolvedProduct{line(1, "app"), disk, off},
		OpenAttributes: []broker.OpenAttribute{
			{EphemeralId: hid(1), AttributeKey: "size", IsMandatory: ptrOf(true), PermittedValues: &[]string{"S", "M"}},
			{EphemeralId: hid(2), AttributeKey: "kind", IsMandatory: ptrOf(true), PermittedValues: &[]string{"x"}},
			{EphemeralId: hid(2), AttributeKey: "skip", IsMandatory: ptrOf(true), IsDisabled: ptrOf(true)},
		},
		AutoResolvedAttributes: []broker.ResolvedAttribute{{EphemeralId: hid(2), AttributeKey: "zone", Value: "z1"}},
	}
	if n := len(f.PrerequisiteRequest(cfg).Products); n != 2 {
		t.Errorf("%d request lines: the inactive member was sent", n)
	}
	held := uuid.MustParse("00000000-0000-4000-8000-0000000009bb")
	var zone broker.PrerequisiteProduct
	_ = json.Unmarshal([]byte(`{"dependentLinks":[{"dependentEphemeralId":"`+hid(1).String()+`","side":"FROM","role":"PARENT"},`+
		`{"dependentEphemeralId":"`+hid(99).String()+`","side":"FROM","role":"PARENT"}]}`), &zone)
	links := zone.DependentLinks
	prq := &emma.Prerequisites{
		Prerequisites: []broker.PrerequisiteProduct{
			{ProductKey: "zone", SatisfiedBy: broker.PrerequisiteProductSatisfiedByPARTIAL, Depth: ptrOf(1), EphemeralIds: &[]uuid.UUID{hid(4), hid(5)},
				ProductInstances: &[]broker.ProductInstance{{ProductInstanceId: held, ProductKey: "zone"}}, DependentLinks: links},
			{ProductKey: "app", SatisfiedBy: broker.PrerequisiteProductSatisfiedByORDER, EphemeralIds: &[]uuid.UUID{hid(1)}},
		},
		AddedProducts: &emma.Configuration{Products: []broker.ResolvedProduct{
			line(4, "zone"), line(5, "zone"), line(6, "peer", "FROM NONE 4", "TO NONE 5"), line(7, "orphan"),
		}},
	}
	details := map[string]*emma.ProductDetail{"disk": {ProductKey: "disk", Attributes: []broker.ProductAttributeDefinition{
		{AttributeKey: "name", ValueType: "string", IsMandatory: true},
		{AttributeKey: "kind", ValueType: "string"},
		{AttributeKey: "skip", ValueType: "string"},
		{AttributeKey: "zone", ValueType: "string"},
	}}, "zone": {ProductKey: "zone", Attributes: []broker.ProductAttributeDefinition{{AttributeKey: "name", ValueType: "string", IsMandatory: true}}}}
	if err := f.AddTopology(Topology{Configuration: cfg, Prerequisites: prq, Products: details}); err != nil {
		t.Fatal(err)
	}
	want := "app[FROM zone, FROM zone, FROM instance 9bb] disk[TO app] zone[] zone[] peer[FROM zone] orphan[]"
	if got := shape(f); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if f.Products[0].Attributes[1].Value != "<required: string, one of S|M>" {
		t.Errorf("app %v", f.Products[0].Attributes)
	}
	d := f.Products[1]
	if d.Quantity != 2 || fmt.Sprint(d.Attributes) != "[{name a-disk} {kind <required: string, one of x>} {zone z1}]" ||
		f.meta[1].filled["zone"] != "the platform (resolution)" {
		t.Errorf("disk %+v %v", d, f.meta[1].filled)
	}
	if f.Products[2].Attributes[0].Value != "a-zone" || f.Products[3].Attributes[0].Value != "a-zone-2" {
		t.Errorf("names %v %v", f.Products[2].Attributes, f.Products[3].Attributes)
	}
	if len(f.reused) != 1 || f.reused[0].By != "the platform" {
		t.Errorf("reused %+v", f.reused)
	}
	if r := f.role(5); r != "added by the platform" {
		t.Errorf("orphan: %s", r)
	}
	// Reusing a product of two lines is refused, as is replacing two
	// reused instances; a link to an instance nobody reuses is "existing".
	if err := f.use("zone", held); err == nil || !strings.Contains(err.Error(), "has 2 lines of zone") {
		t.Errorf("two lines: %v", err)
	}
	f.reused = append(f.reused, Reuse{ProductKey: "zone", InstanceID: hid(98)})
	f.Products = f.Products[:1]
	f.meta = f.meta[:1]
	if err := f.use("zone", held); err == nil || !strings.Contains(err.Error(), "several instances of zone") {
		t.Errorf("two reused: %v", err)
	}
	if d := f.meta[0].def("nosuch"); d.ValueType != "value" {
		t.Errorf("def %+v", d)
	}
	// A product the answers name without its detail gets an empty line.
	g := Template(TemplateInput{Product: root, Name: "b", ID: hid(1)})
	if err := g.AddTopology(Topology{Configuration: &emma.Configuration{Products: []broker.ResolvedProduct{line(1, "app"), line(2, "x", "TO PARENT 1")}}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(g.Products[1]); string(b) != `{"productKey":"x","operationType":"CREATE","ephemeralId":"00000000-0000-4000-8000-000000000002",`+
		`"links":[{"side":"TO","counterpartEphemeralId":"00000000-0000-4000-8000-000000000001"}],"attributes":{}}` {
		t.Errorf("x %s", b)
	}
	if platform(broker.ResolvedAttribute{ResolvedBy: ptrOf(broker.ResolvedAttributeResolvedByEDGEBINDING)}) != "the platform (edge binding)" {
		t.Error("platform")
	}
}

// TestLink_StatedFromBothEnds: the platform may give one edge as an edge of
// the child line and as a dependent link of the parent (DigitalOcean's
// sg-rule-ssh and security-group); the file states it once, or the plan is
// refused with ERR_VALIDATION.
func TestLink_StatedFromBothEnds(t *testing.T) {
	sg, rule, vm := uuid.New(), uuid.New(), uuid.New()
	f := &File{Products: []Line{{ProductKey: "security-group"}, {ProductKey: "sg-rule-ssh"}, {ProductKey: "virtual-machine"}},
		meta: []lineMeta{{id: sg}, {id: rule}, {id: vm}}}
	f.link(rule, Link{Side: "TO", CounterpartEphemeralID: sg.String()})
	f.link(sg, Link{Side: "FROM", CounterpartEphemeralID: rule.String()}) // the same edge, from the other end
	f.link(vm, Link{Side: "FROM", CounterpartEphemeralID: rule.String()}) // another edge
	f.link(rule, Link{Side: "TO", CounterpartEphemeralID: sg.String()})   // a repeat
	if got, want := shape(f), "security-group[] sg-rule-ssh[TO security-group] virtual-machine[FROM sg-rule-ssh]"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestLink_Outside: a link from or to a line not in the file is left out.
func TestLink_Outside(t *testing.T) {
	sg := uuid.New()
	f := &File{Products: []Line{{ProductKey: "security-group"}}, meta: []lineMeta{{id: sg}}}
	f.link(sg, Link{Side: "TO", CounterpartEphemeralID: uuid.NewString()})
	f.link(uuid.New(), Link{Side: "TO", CounterpartEphemeralID: sg.String()})
	if got := shape(f); got != "security-group[]" {
		t.Errorf("got %s", got)
	}
}
