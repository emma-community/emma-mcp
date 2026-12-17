package testutil

// The plan, preset, instance and order routes of the fake gateway, answered
// with the fixtures emma-cli-v3 recorded on dev and scrubbed
// (internal/testutil/testdata at origin/main ec5c3bd; from the SDK's
// testdata/dev where the SDK has them). The ids are the CLI's.

import (
	"net/http"
	"sync"
)

// Fixture ids of the state routes.
const (
	// PlanID is an orderable saved plan (testdata/plan-created.json);
	// BlockedPlanID one with blockers (testdata/plan-blocked.json).
	PlanID        = "00000000-0000-4000-8000-000000000029"
	BlockedPlanID = "00000000-0000-4000-8000-0000000000b1"
	// OrderID is the completed order that created NetworkID.
	OrderID = "00000000-0000-4000-8000-000000000109"
	// VMID is a running virtual machine.
	VMID = "00000000-0000-4000-8000-000000000201"
	// PresetID is the first preset of the list.
	PresetID = "00000000-0000-4000-8000-00000000010e"
)

// State installs the routes the plan, preset, instance and order reads
// call: the plans (paged by the size asked), PlanID and BlockedPlanID; the
// presets (paged) and PresetID; the instances, NetworkID and VMID with
// their operations; the orders, OrderID completed and its changes.
func (g *Gateway) State() {
	g.On("GET", "{scope}/deployment-plans", PagedFixture("plans.json"))
	g.On("GET", "{scope}/deployment-plans/"+PlanID, Reply(http.StatusOK, "plan-created.json"))
	g.On("GET", "{scope}/deployment-plans/"+BlockedPlanID, Reply(http.StatusOK, "plan-blocked.json"))
	g.On("GET", "/v2/presets", PagedFixture("presets.json"))
	g.On("GET", "/v2/presets/"+PresetID, Reply(http.StatusOK, "preset.json"))
	g.On("GET", "{scope}/product-instances", Reply(http.StatusOK, "instances.json"))
	g.On("GET", "{scope}/product-instances/"+NetworkID, Reply(http.StatusOK, "instance.json"))
	g.On("GET", "{scope}/product-instances/"+NetworkID+"/operations", Reply(http.StatusOK, "instance-operations.json"))
	g.On("GET", "{scope}/product-instances/"+VMID, Reply(http.StatusOK, "instance-vm-on.json"))
	g.On("GET", "{scope}/product-instances/"+VMID+"/operations", Reply(http.StatusOK, "instance-vm-operations.json"))
	g.On("GET", "{scope}/orders", Reply(http.StatusOK, "orders.json"))
	g.On("GET", "{scope}/orders/"+OrderID, Reply(http.StatusOK, "order-status-completed.json"))
	g.On("GET", "{scope}/orders/"+OrderID+"/product-instance-changes", Reply(http.StatusOK, "order-changes.json"))
}

// Sequence answers the n-th call with hs[n], and every call after the last
// with the last. Copied from emma-cli-v3 internal/testutil (origin/main
// ec5c3bd).
func Sequence(hs ...http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex
	n := 0
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := hs[min(n, len(hs)-1)]
		n++
		mu.Unlock()
		h(w, r)
	}
}
