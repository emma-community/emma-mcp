package server

// Ported from emma-cli-v3 internal/cli/configlink_test.go (branch
// no-tickets/sdk-v0.4.0 cfea2f6): the plan arrives as the plan argument of
// emma_plan_check and emma_plan_create, not as a file; there is no apply.

import (
	"encoding/json"
	"strings"
	"testing"
)

// nodeGroupLink is a Kubernetes cluster's link to a node group
// configuration (broker v0.2.5 LinkRef), compact and with its keys in the
// order the SDK writes them.
const nodeGroupLink = `{"configuration":{"attributes":{"dataCenterName":"fsn1","providerComputeType":"cx22"},` +
	`"parts":{"virtualMachine.volume":[{"sizeGb":16,"type":"ssd"}]}},` +
	`"counterpartConfigurationId":"00000000-0000-4000-8000-0000000c0f01",` +
	`"counterpartProductKey":"kubernetes-node-group",` +
	`"linkAttributes":{"priority":1},"side":"FROM"}`

// nodeGroupPlan is a plan of one cluster line with a node group
// configuration and a link to a running network.
const nodeGroupPlan = `{"name": "k8s", "products": [{"productKey": "kubernetes-cluster",
  "ephemeralId": "00000000-0000-4000-8000-0000000c0001",
  "attributes": {"name": "k8s"},
  "links": [` + nodeGroupLink + `,
    {"side": "TO", "counterpartProductInstanceId": "00000000-0000-4000-8000-0000000c0002"}]}]}`

// TestPlan_ConfigurationLink: emma_plan_check and emma_plan_create send a
// plan's configuration link to the broker byte for byte, beside its other
// links.
func TestPlan_ConfigurationLink(t *testing.T) {
	for _, tc := range []struct{ tool, path string }{
		{"emma_plan_check", "{scope}/deployment-plan-checks"},
		{"emma_plan_create", "{scope}/deployment-plans"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			cs, g := writeServer(t)
			var plan map[string]any
			if err := json.Unmarshal([]byte(nodeGroupPlan), &plan); err != nil {
				t.Fatal(err)
			}
			ok(t, cs, tc.tool, map[string]any{"plan": plan}, new(any))
			reqs := g.Requests("POST", tc.path)
			if len(reqs) != 1 {
				t.Fatalf("%d requests to %s", len(reqs), tc.path)
			}
			want := `"links":[` + nodeGroupLink + `,{"counterpartProductInstanceId":"00000000-0000-4000-8000-0000000c0002","side":"TO"}]`
			if b := reqs[0].Body; !strings.Contains(b, want) {
				t.Errorf("body lacks %s:\n%s", want, b)
			}
		})
	}
}
