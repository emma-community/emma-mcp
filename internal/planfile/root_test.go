package planfile

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
)

func TestSetRoot(t *testing.T) {
	f, top := recorded(t, "prerequisite-resolution-vm.json")
	f.SetRoot("cpuCount", 2)    // replaces a placeholder
	f.SetRoot("diskSizeGb", 40) // adds an attribute the template left out
	vm := f.Products[0].Attributes
	if v := vm[indexOf(vm, "cpuCount")].Value; v != 2 || f.meta[0].filled["cpuCount"] != "attributes" {
		t.Errorf("cpuCount %v", v)
	}
	if v := vm[len(vm)-1]; v.Key != "diskSizeGb" || v.Value != 40 {
		t.Errorf("last %v", v)
	}
	// Set before the topology, the values are sent to the platform.
	sent := map[string]any{}
	for _, a := range *f.ConfigurationRequest().Attributes {
		sent[a.AttributeKey] = a.Value
	}
	if sent["cpuCount"] != 2 || sent["diskSizeGb"] != 40 {
		t.Errorf("sent %v", sent)
	}
	if err := f.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range f.Needs() {
		got = append(got, fmt.Sprintf("%s %s %s %q (%s)", n.Path, n.ProductKey, n.Attribute, n.Expect, n.Role))
	}
	want := `[products[0].attributes.ramSizeMb virtual-machine ramSizeMb "<required: integer>" (the product asked for) ` +
		`products[0].attributes.providerComputeType virtual-machine providerComputeType "<required: string>" (the product asked for) ` +
		`products[1].attributes.providerDiskType volume providerDiskType "<required: string>" (created with products[0]) ` +
		`products[3].attributes.cidr subnet cidr "<required: string>" (needed by products[0])]`
	if fmt.Sprint(got) != want {
		t.Errorf("needs\n got %v\nwant %s", got, want)
	}
	if len(f.Reused()) != 0 {
		t.Errorf("reused %v", f.Reused())
	}
	top.Use = map[string]uuid.UUID{"subnet": hid(9)}
	g, _ := recorded(t, "prerequisite-resolution-vm.json")
	if err := g.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	if r := g.Reused(); len(r) != 1 || r[0].ProductKey != "subnet" || r[0].By != "--use" {
		t.Errorf("reused %+v", r)
	}
	if n := (&File{Products: []Line{{Attributes: Attrs{}}}, meta: []lineMeta{{}}}).Needs(); n == nil || len(n) != 0 {
		t.Errorf("needs of nothing %v", n)
	}
}
