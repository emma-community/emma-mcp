package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

var stateTools = []string{"emma_plans_list", "emma_plan_get", "emma_presets_list", "emma_preset_get", "emma_instances_list",
	"emma_instance_get", "emma_orders_list", "emma_order_get", "emma_order_wait"}

// fastWait polls every millisecond and makes one timeoutSeconds 20 ms.
var fastWait = waitTuning{second: 20 * time.Millisecond, interval: time.Millisecond, maxInterval: 2 * time.Millisecond}

// stateServer is a client of a server on a fake gateway with the state
// routes, waiting fast.
func stateServer(t *testing.T) (*mcp.ClientSession, *testutil.Gateway) {
	t.Helper()
	g := testutil.NewGateway(t)
	g.State()
	return connect(t, New(serviceApp(g, testutil.ClientSecret), Options{wait: fastWait})), g
}

func TestListTools_State(t *testing.T) {
	cs, g := stateServer(t)
	byName := map[string]*mcp.Tool{}
	for _, tl := range listTools(t, cs) {
		byName[tl.Name] = tl
	}
	type prop struct {
		Type  any `json:"type"`
		Items *struct {
			Enum []string `json:"enum"`
		} `json:"items"`
		Minimum, Maximum, Default *float64
	}
	type schema struct {
		Type       string          `json:"type"`
		Properties map[string]prop `json:"properties"`
		Required   []string        `json:"required"`
		AnyOf      []struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"anyOf"`
	}
	inputs := map[string][]string{
		"emma_plans_list": {"limit", "cursor"}, "emma_plan_get": {"planId"},
		"emma_presets_list": {"types", "statuses", "key", "limit", "cursor"}, "emma_preset_get": {"presetId"},
		"emma_instances_list": {"products", "statuses", "tags", "limit", "cursor"}, "emma_instance_get": {"instanceId"},
		"emma_orders_list": {"stages", "sources", "planId", "query", "limit", "cursor"}, "emma_order_get": {"orderId"},
		"emma_order_wait": {"orderId", "timeoutSeconds"},
	}
	required := map[string]string{"emma_plan_get": "planId", "emma_preset_get": "presetId", "emma_instance_get": "instanceId",
		"emma_order_get": "orderId", "emma_order_wait": "orderId"}
	outputs := map[string][]string{
		"emma_plans_list": {"items", "nextCursor"}, "emma_plan_get": {"plan"},
		"emma_presets_list": {"items", "nextCursor"}, "emma_preset_get": {"preset"},
		"emma_instances_list": {"items", "nextCursor"}, "emma_instance_get": {"instance", "operations"},
		"emma_orders_list": {"items", "nextCursor"}, "emma_order_get": {"order", "changes"},
		"emma_order_wait": {"order", "done"},
	}
	enums := map[string]map[string][]string{
		"emma_presets_list":   {"types": presetTypes, "statuses": presetStatuses},
		"emma_instances_list": {"statuses": instanceStatuses},
		"emma_orders_list":    {"stages": orderStages, "sources": orderSources},
	}
	for _, name := range stateTools {
		tl := byName[name]
		if tl == nil {
			t.Fatalf("no tool %s", name)
		}
		a := tl.Annotations
		if a == nil || !a.ReadOnlyHint || !a.IdempotentHint || a.OpenWorldHint == nil || !*a.OpenWorldHint || a.DestructiveHint != nil {
			t.Errorf("%s: annotations %+v", name, a)
		}
		var in, out schema
		decode(t, tl.InputSchema, &in)
		decode(t, tl.OutputSchema, &out)
		if len(in.Properties) != len(inputs[name]) {
			t.Errorf("%s: input properties %v", name, in.Properties)
		}
		for _, p := range inputs[name] {
			if _, ok := in.Properties[p]; !ok {
				t.Errorf("%s: input lacks %s", name, p)
			}
		}
		if r := required[name]; (r == "" && len(in.Required) != 0) || (r != "" && !slices.Equal(in.Required, []string{r})) {
			t.Errorf("%s: required %v", name, in.Required)
		}
		if l, ok := in.Properties["limit"]; ok && (*l.Minimum != 1 || *l.Maximum != 100 || *l.Default != 20) {
			t.Errorf("%s: limit %+v", name, l)
		}
		for p, want := range enums[name] {
			if got := in.Properties[p]; got.Items == nil || !slices.Equal(got.Items.Enum, want) {
				t.Errorf("%s: %s is not the enum %v: %+v", name, p, want, got)
			}
		}
		if out.Type != "object" || len(out.AnyOf) != 2 {
			t.Fatalf("%s: outputSchema %+v", name, out)
		}
		for _, p := range outputs[name] {
			if _, ok := out.AnyOf[0].Properties[p]; !ok {
				t.Errorf("%s: output lacks %s", name, p)
			}
		}
		if _, ok := out.AnyOf[1].Properties["hint"]; !ok {
			t.Errorf("%s: the second branch is not the error", name)
		}
		b, _ := json.Marshal(tl.OutputSchema)
		if strings.Contains(string(b), `"maxItems":16`) {
			t.Errorf("%s: a UUID is inferred as a byte array", name)
		}
	}
	var wait schema
	decode(t, byName["emma_order_wait"].InputSchema, &wait)
	if w := wait.Properties["timeoutSeconds"]; *w.Minimum != 1 || *w.Maximum != 25 || *w.Default != 20 {
		t.Errorf("timeoutSeconds %+v", w)
	}
	if g.Issues.Load() != 0 {
		t.Error("listing the tools called the API")
	}
}

// TestPlansList_Pages: a cursor round trip reads every plan once.
func TestPlansList_Pages(t *testing.T) {
	cs, g := stateServer(t)
	var ids []string
	args := map[string]any{"limit": 2}
	for pages := 1; ; pages++ {
		var out PlanList
		line := ok(t, cs, "emma_plans_list", args, &out)
		for _, p := range out.Items {
			ids = append(ids, p.PlanId.String())
		}
		if out.NextCursor == "" {
			if pages != 3 || strings.Contains(line, "nextCursor") || !strings.HasPrefix(line, "1 of 5 plans: ") {
				t.Errorf("last page %d: %q", pages, line)
			}
			break
		}
		if !strings.HasSuffix(line, " · more with nextCursor") || !strings.HasPrefix(line, "2 of 5 plans: ") {
			t.Errorf("summary %q", line)
		}
		args = map[string]any{"cursor": out.NextCursor}
		if pages > 3 {
			t.Fatal("no last page")
		}
	}
	if len(ids) != 5 || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != 5 || ids[0] != testutil.PlanID {
		t.Errorf("ids %v", ids)
	}
	var queries []string
	for _, r := range g.Requests("GET", "{scope}/deployment-plans") {
		queries = append(queries, r.Query)
	}
	if strings.Join(queries, " ") != "page=0&size=2 page=1&size=2 page=2&size=2" {
		t.Errorf("queries %v", queries)
	}
}

func TestPlansList_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_plans_list", map[string]any{"cursor": "nope"}, toolerr.CodeUsage, "is not one this server returned")
	g.On("GET", "{scope}/deployment-plans", testutil.Reply(http.StatusOK, `{"content":null,"number":0,"size":20,"totalElements":0,"totalPages":0}`))
	var out PlanList
	if line := ok(t, cs, "emma_plans_list", nil, &out); out.Items == nil || line != "0 of 0 plans: " {
		t.Errorf("empty: %q %+v", line, out)
	}
	g.On("GET", "{scope}/deployment-plans", testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"RBAC: access denied"}`))
	fails(t, cs, "emma_plans_list", nil, toolerr.CodeAuth, "RBAC")
}

func TestPlanGet(t *testing.T) {
	cs, _ := stateServer(t)
	var out struct {
		Plan struct {
			PlanID          string  `json:"planId"`
			ProjectionToken *string `json:"projectionToken"`
			IsExecutable    bool    `json:"isExecutable"`
		} `json:"plan"`
	}
	line := ok(t, cs, "emma_plan_get", map[string]any{"planId": testutil.PlanID}, &out)
	if out.Plan.PlanID != testutil.PlanID || out.Plan.ProjectionToken == nil || *out.Plan.ProjectionToken != "fixture-token-v1" || !out.Plan.IsExecutable {
		t.Errorf("plan %+v", out.Plan)
	}
	if !strings.HasPrefix(line, "Plan "+testutil.PlanID+" (") || !strings.HasSuffix(line, " · orderable") || !strings.Contains(line, "/month") {
		t.Errorf("summary %q", line)
	}
	line = ok(t, cs, "emma_plan_get", map[string]any{"planId": testutil.BlockedPlanID}, &out)
	if want := "Plan " + testutil.BlockedPlanID + " (sdk-b4-live) v1 · 2 lines · EUR 0.00/month (ESTIMATED) · limits 1 breached · " +
		"money limits DISABLED · not orderable, 2 blockers: PREREQUISITE_UNSATISFIABLE subnet: no network to attach the subnet to; " +
		"LIMIT_EXCEEDED: the project's vCPU quota is exhausted"; out.Plan.IsExecutable || line != want {
		t.Errorf("blocked:\n got %q\nwant %q", line, want)
	}
}

func TestPlanGet_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_plan_get", map[string]any{"planId": "x"}, toolerr.CodeUsage, `planId "x" is not a UUID`)
	gone := "00000000-0000-4000-8000-0000000009ab"
	g.On("GET", "{scope}/deployment-plans/"+gone, testutil.Reply(http.StatusNotFound, "plan-gone.json"))
	e := fails(t, cs, "emma_plan_get", map[string]any{"planId": gone}, toolerr.CodeNotFound, "not found")
	if e.Details["status"] != float64(http.StatusNotFound) || !strings.Contains(e.Hint, "list") {
		t.Errorf("error %+v", e)
	}
}

func TestPresetsList(t *testing.T) {
	cs, g := stateServer(t)
	var out PresetList
	line := ok(t, cs, "emma_presets_list", map[string]any{"types": []string{"ORDER_TEMPLATE", "WORKFLOW"}, "statuses": []string{"PUBLISHED"},
		"key": "my-preset", "limit": 3}, &out)
	if len(out.Items) != 3 || out.Items[0].PresetId.String() != testutil.PresetID || out.NextCursor == "" {
		t.Errorf("presets %d, next %q", len(out.Items), out.NextCursor)
	}
	if !strings.HasPrefix(line, "3 of 5 presets: ") || !strings.HasSuffix(line, " · more with nextCursor") {
		t.Errorf("summary %q", line)
	}
	q := g.Requests("GET", "/v2/presets")[0].Query
	for _, part := range []string{"presetType=ORDER_TEMPLATE", "presetType=WORKFLOW", "lifecycleStatus=PUBLISHED", "presetKey=my-preset", "size=3", "page=0"} {
		if !strings.Contains(q, part) {
			t.Errorf("query %q lacks %s", q, part)
		}
	}
	next := out.NextCursor
	out = PresetList{}
	ok(t, cs, "emma_presets_list", map[string]any{"cursor": next}, &out)
	if len(out.Items) != 2 || out.NextCursor != "" {
		t.Errorf("page 2: %d, next %q", len(out.Items), out.NextCursor)
	}
}

func TestPresetsList_Errors(t *testing.T) {
	cs, g := stateServer(t)
	// The input schema's enum refuses a type the CLI does not know.
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_presets_list", Arguments: map[string]any{"types": []string{"NOPE"}}}); err == nil && !res.IsError {
		t.Error("type NOPE accepted")
	}
	g.On("GET", "/v2/presets", testutil.Reply(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","message":"down"}`))
	e := fails(t, cs, "emma_presets_list", nil, toolerr.CodeUnknown, "down")
	if !strings.Contains(e.Hint, "safe") {
		t.Errorf("hint %q", e.Hint)
	}
	fails(t, cs, "emma_presets_list", map[string]any{"cursor": "eyJwIjowLCJzIjoxMH0"}, toolerr.CodeUsage, "cursor")
}

// TestPresetsList_GatewayPage: a gateway's HTML page labelled JSON on a
// status the spec declares (502) is the HTTP answer it is, with its status
// and the start of the page; SDK v0.3.0 made it an undecodable answer with
// no status.
func TestPresetsList_GatewayPage(t *testing.T) {
	cs, g := stateServer(t)
	g.On("GET", "/v2/presets", testutil.Reply(http.StatusBadGateway, "<html><body><h1>502 Bad Gateway</h1></body></html>"))
	e := fails(t, cs, "emma_presets_list", nil, toolerr.CodeUnknown, "HTTP 502")
	if e.Details["status"] != float64(http.StatusBadGateway) || e.Details["reason"] != errclass.CodeNoUsableAnswer ||
		!strings.Contains(fmt.Sprint(e.Details["bodyPreview"]), "502 Bad Gateway") || !strings.Contains(e.Hint, "safe") {
		t.Errorf("error %+v", e)
	}
	if strings.Contains(e.Message, "undecodable") {
		t.Errorf("message %q", e.Message)
	}
}

func TestPresetGet(t *testing.T) {
	cs, g := stateServer(t)
	var out struct {
		Preset struct {
			PresetID  string `json:"presetId"`
			PresetKey string `json:"presetKey"`
		} `json:"preset"`
	}
	line := ok(t, cs, "emma_preset_get", map[string]any{"presetId": testutil.PresetID}, &out)
	if out.Preset.PresetID != testutil.PresetID || out.Preset.PresetKey == "" || !strings.HasPrefix(line, "Preset "+testutil.PresetID+" "+out.Preset.PresetKey+" (") {
		t.Errorf("preset %+v %q", out, line)
	}
	if want := " (TAG_DIRECTORY) v1 PUBLISHED · scope COMPANY · deployable · 1 products"; !strings.HasSuffix(line, want) {
		t.Errorf("summary %q", line)
	}
	fails(t, cs, "emma_preset_get", map[string]any{"presetId": ""}, toolerr.CodeUsage, "presetId")
	other := "00000000-0000-4000-8000-0000000009ac"
	g.On("GET", "/v2/presets/"+other, testutil.Reply(http.StatusNotFound, `{"code":"NOT_FOUND","message":"Preset not found"}`))
	fails(t, cs, "emma_preset_get", map[string]any{"presetId": other}, toolerr.CodeNotFound, "Preset not found")
}

func TestInstancesList(t *testing.T) {
	cs, g := stateServer(t)
	var out InstanceList
	line := ok(t, cs, "emma_instances_list", map[string]any{"products": []string{"network", "virtual-machine"}, "statuses": []string{"ACTIVE"},
		"tags": []string{"env:prod", "team"}}, &out)
	if len(out.Items) != 2 || out.Items[0].ProductInstanceId.String() != testutil.NetworkID || out.NextCursor != "" {
		t.Errorf("instances %+v", out)
	}
	if line != "2 of 2 instances: network sdk-b5-live (ACTIVE), virtual-machine cli-vm (ACTIVE, POWERED_ON)" {
		t.Errorf("summary %q", line)
	}
	q := g.Requests("GET", "{scope}/product-instances")[0].Query
	for _, part := range []string{"productKey=network", "productKey=virtual-machine", "status=ACTIVE", "env%3Aprod", "=team", "size=20"} {
		if !strings.Contains(q, part) {
			t.Errorf("query %q lacks %s", q, part)
		}
	}
}

func TestInstancesList_Errors(t *testing.T) {
	cs, g := stateServer(t)
	for _, tag := range []string{"", ":prod", " :x"} {
		fails(t, cs, "emma_instances_list", map[string]any{"tags": []string{"env", tag}}, toolerr.CodeUsage, "want KEY:VALUE or KEY")
	}
	if len(g.Requests("GET", "{scope}/product-instances")) != 0 {
		t.Error("a bad tag reached the API")
	}
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_instances_list", Arguments: map[string]any{"statuses": []string{"PAUSED"}}}); err == nil && !res.IsError {
		t.Error("status PAUSED accepted")
	}
	fails(t, cs, "emma_instances_list", map[string]any{"cursor": "x"}, toolerr.CodeUsage, "cursor")
	g.On("GET", "{scope}/product-instances", testutil.Reply(http.StatusBadRequest, `{"code":"INVALID_FILTER","message":"bad filter"}`))
	fails(t, cs, "emma_instances_list", nil, "INVALID_FILTER", "bad filter")
	g.On("GET", "{scope}/product-instances", testutil.Reply(http.StatusOK, `{"content":[],"number":0,"size":20,"totalElements":0,"totalPages":0,"last":true,"productKeyTotals":[]}`))
	var out InstanceList
	if line := ok(t, cs, "emma_instances_list", nil, &out); out.Items == nil || line != "0 of 0 instances: " {
		t.Errorf("empty: %q", line)
	}
}

func TestInstanceGet(t *testing.T) {
	cs, _ := stateServer(t)
	var out InstanceInfo
	line := ok(t, cs, "emma_instance_get", map[string]any{"instanceId": testutil.VMID}, &out)
	if out.Instance.ProductInstanceId.String() != testutil.VMID || len(out.Operations.Operations) != 4 {
		t.Errorf("instance %+v", out)
	}
	if line != "Instance "+testutil.VMID+" virtual-machine cli-vm (ACTIVE, POWERED_ON) · hetzner · eligible now: PAUSE, REBOOT, DELETE" {
		t.Errorf("summary %q", line)
	}
	line = ok(t, cs, "emma_instance_get", map[string]any{"instanceId": testutil.NetworkID}, &out)
	if !strings.HasSuffix(line, " · eligible now: DELETE") {
		t.Errorf("network: %q", line)
	}
}

func TestInstanceGet_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_instance_get", map[string]any{"instanceId": "vm-1"}, toolerr.CodeUsage, `instanceId "vm-1" is not a UUID`)
	gone := "00000000-0000-4000-8000-0000000009aa"
	g.On("GET", "{scope}/product-instances/"+gone, testutil.Reply(http.StatusNotFound, "instance-gone.json"))
	fails(t, cs, "emma_instance_get", map[string]any{"instanceId": gone}, toolerr.CodeNotFound, "")
	// The instance reads, its operations do not.
	g.On("GET", "{scope}/product-instances/"+testutil.VMID+"/operations", testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"no"}`))
	fails(t, cs, "emma_instance_get", map[string]any{"instanceId": testutil.VMID}, toolerr.CodeAuth, "no")
	// No operations at all.
	g.On("GET", "{scope}/product-instances/"+testutil.VMID+"/operations", testutil.Reply(http.StatusOK, `{"operations":null}`))
	var out InstanceInfo
	if line := ok(t, cs, "emma_instance_get", map[string]any{"instanceId": testutil.VMID}, &out); !strings.HasSuffix(line, "eligible now: none") ||
		out.Operations.Operations == nil {
		t.Errorf("no operations: %q", line)
	}
}

func TestOrdersList(t *testing.T) {
	cs, g := stateServer(t)
	var out OrderList
	line := ok(t, cs, "emma_orders_list", map[string]any{"stages": []string{"DONE"}, "sources": []string{"PLAN", "API"},
		"planId": testutil.PlanID, "query": "web", "limit": 5}, &out)
	if len(out.Items) != 5 || out.NextCursor == "" {
		t.Errorf("orders %d, next %q", len(out.Items), out.NextCursor)
	}
	if !strings.HasPrefix(line, "5 of 102 orders: Delete network-calm-delta-priv and 11 more completed, ") || !strings.HasSuffix(line, " · more with nextCursor") {
		t.Errorf("summary %q", line)
	}
	q := g.Requests("GET", "{scope}/orders")[0].Query
	for _, part := range []string{"stage=DONE", "source=PLAN", "source=API", "deploymentPlanId=" + testutil.PlanID, "q=web", "size=5"} {
		if !strings.Contains(q, part) {
			t.Errorf("query %q lacks %s", q, part)
		}
	}
	// The cursor reads the next page at the same size.
	ok(t, cs, "emma_orders_list", map[string]any{"cursor": out.NextCursor}, &out)
	if q := g.Requests("GET", "{scope}/orders")[1].Query; !strings.Contains(q, "page=1") || !strings.Contains(q, "size=5") {
		t.Errorf("page 2 query %q", q)
	}
	// Without totals, a full page may have a successor; a short one is the last.
	g.On("GET", "{scope}/orders", testutil.Reply(http.StatusOK, `{"content":[{"orderId":"`+testutil.OrderID+`","status":"completed","stage":"DONE","orderType":"create","createdBy":{},"resources":[]}],"page":{},"counts":{}}`))
	ok(t, cs, "emma_orders_list", map[string]any{"limit": 1}, &out)
	if out.NextCursor == "" {
		t.Error("a full page without totals has no next cursor")
	}
	out = OrderList{}
	line = ok(t, cs, "emma_orders_list", map[string]any{"limit": 2}, &out)
	if out.NextCursor != "" || line != "1 of 1 orders: "+testutil.OrderID+" completed" {
		t.Errorf("short page: %q %q", out.NextCursor, line)
	}
}

func TestOrdersList_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_orders_list", map[string]any{"planId": "plan-1"}, toolerr.CodeUsage, `planId "plan-1" is not a UUID`)
	fails(t, cs, "emma_orders_list", map[string]any{"cursor": "x"}, toolerr.CodeUsage, "cursor")
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_orders_list", Arguments: map[string]any{"stages": []string{"done"}}}); err == nil && !res.IsError {
		t.Error("stage done accepted")
	}
	g.On("GET", "{scope}/orders", testutil.Reply(http.StatusOK, `{"content":null,"page":{"number":0,"size":20,"totalElements":0,"totalPages":0},"counts":{}}`))
	var out OrderList
	if line := ok(t, cs, "emma_orders_list", nil, &out); out.Items == nil || line != "0 of 0 orders: " || out.NextCursor != "" {
		t.Errorf("empty: %q", line)
	}
	g.On("GET", "{scope}/orders", testutil.Reply(http.StatusUnauthorized, `{"code":"UNAUTHORIZED","message":"expired"}`))
	fails(t, cs, "emma_orders_list", nil, toolerr.CodeAuth, "expired")
}

func TestOrderGet(t *testing.T) {
	cs, _ := stateServer(t)
	var out OrderInfo
	line := ok(t, cs, "emma_order_get", map[string]any{"orderId": testutil.OrderID}, &out)
	if out.Order.OrderId.String() != testutil.OrderID || len(out.Changes.ProductInstances) != 1 || !out.Changes.ProductInstances[0].Created {
		t.Errorf("order %+v", out)
	}
	if line != "Order "+testutil.OrderID+" (sdk-b5-live) completed · DONE · create · 1 instances: network -→ACTIVE" {
		t.Errorf("summary %q", line)
	}
}

func TestOrderGet_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_order_get", map[string]any{"orderId": "1"}, toolerr.CodeUsage, `orderId "1" is not a UUID`)
	gone := "00000000-0000-4000-8000-0000000009ad"
	g.On("GET", "{scope}/orders/"+gone, testutil.Reply(http.StatusNotFound, `{"code":"NOT_FOUND","message":"Order not found"}`))
	fails(t, cs, "emma_order_get", map[string]any{"orderId": gone}, toolerr.CodeNotFound, "Order not found")
	g.On("GET", "{scope}/orders/"+testutil.OrderID+"/product-instance-changes", testutil.Reply(http.StatusInternalServerError, `{"code":"INTERNAL","message":"boom"}`))
	fails(t, cs, "emma_order_get", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeUnknown, "boom")
	// A failed order's reason is in the summary.
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusOK,
		strings.Replace(string(testutil.Fixture("order-status-failed.json")), "provider refused the network", `provider refused\nthe network`, 1)))
	g.On("GET", "{scope}/orders/"+testutil.OrderID+"/product-instance-changes", testutil.Reply(http.StatusOK, "order-changes.json"))
	var out OrderInfo
	if line := ok(t, cs, "emma_order_get", map[string]any{"orderId": testutil.OrderID}, &out); !strings.Contains(line, " failed · ATTENTION · create · provider refused the network · ") {
		t.Errorf("failed: %q", line)
	}
}

// progressClient connects a client that records the progress notifications
// it receives.
func progressClient(t *testing.T, g *testutil.Gateway) (*mcp.ClientSession, func() []*mcp.ProgressNotificationParams) {
	t.Helper()
	var mu sync.Mutex
	var got []*mcp.ProgressNotificationParams
	st, ct := mcp.NewInMemoryTransports()
	ss, err := New(serviceApp(g, testutil.ClientSecret), Options{wait: fastWait}).Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, r.Params)
		},
	})
	cs, err := client.Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, func() []*mcp.ProgressNotificationParams {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// callWithProgress calls tool with a progress token and checks the result
// against its outputSchema.
func callWithProgress(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	p := &mcp.CallToolParams{Name: tool, Arguments: args}
	p.SetProgressToken("wait-1")
	res, err := cs.CallTool(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	conforms(t, cs, tool, res)
	return res
}

// TestOrderWait_DoneAtOnce: a finished order returns at the first read.
func TestOrderWait_DoneAtOnce(t *testing.T) {
	cs, g := stateServer(t)
	var out OrderWait
	line := ok(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, &out)
	if !out.Done || out.Order.Status != "completed" || line != "Order "+testutil.OrderID+" (sdk-b5-live) completed · DONE · create" {
		t.Errorf("wait %+v %q", out, line)
	}
	if n := len(g.Requests("GET", "{scope}/orders/"+testutil.OrderID)); n != 1 {
		t.Errorf("%d polls, want 1", n)
	}
}

// TestOrderWait_Progress: an order that runs, then completes, is reported
// at every read to a client that sent a progress token.
func TestOrderWait_Progress(t *testing.T) {
	g := testutil.NewGateway(t)
	g.State()
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Sequence(
		testutil.Reply(http.StatusOK, "order-status-accepted.json"),
		testutil.Reply(http.StatusOK, strings.Replace(string(testutil.Fixture("order-status-accepted.json")), `"accepted"`, `"running"`, 1)),
		testutil.Reply(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","message":"blip"}`),
		testutil.Reply(http.StatusOK, "order-status-completed.json")))
	cs, notes := progressClient(t, g)
	res := callWithProgress(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID, "timeoutSeconds": 25})
	var out OrderWait
	decode(t, res.StructuredContent, &out)
	if res.IsError || !out.Done {
		t.Fatalf("wait %+v", res)
	}
	var got []*mcp.ProgressNotificationParams
	for range 100 { // notifications may trail the result
		if got = notes(); len(got) == 3 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if len(got) != 3 {
		t.Fatalf("%d notifications, want 3 (one per status read)", len(got))
	}
	for i, n := range got {
		if n.ProgressToken != "wait-1" || n.Total != (25*fastWait.second).Seconds() || (i > 0 && n.Progress <= got[i-1].Progress) {
			t.Errorf("notification %d: %+v", i, n)
		}
	}
	for i, want := range []string{"accepted", "running", "completed"} {
		if !strings.Contains(got[i].Message, "order "+testutil.OrderID+" "+want+" (") {
			t.Errorf("notification %d: %q", i, got[i].Message)
		}
	}
	// Without a token, nothing is sent.
	ok(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, &out)
	time.Sleep(5 * time.Millisecond)
	if len(notes()) != 3 {
		t.Error("notifications without a progress token")
	}
}

// TestOrderWait_Timeout: an order still running when the time is up is no
// error: done false and its last status.
func TestOrderWait_Timeout(t *testing.T) {
	cs, g := stateServer(t)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusOK, "order-status-accepted.json"))
	var out OrderWait
	start := time.Now()
	line := ok(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID, "timeoutSeconds": 2}, &out)
	if out.Done || out.Order == nil || out.Order.Status != "accepted" {
		t.Errorf("wait %+v", out)
	}
	if !strings.HasSuffix(line, "· still running after 2s: call emma_order_wait again; do not order again") {
		t.Errorf("summary %q", line)
	}
	if d := time.Since(start); d < 2*fastWait.second || d > time.Second {
		t.Errorf("waited %s", d)
	}
	if n := len(g.Requests("GET", "{scope}/orders/"+testutil.OrderID)); n < 2 {
		t.Errorf("%d polls", n)
	}
}

// TestOrderWait_Failed: a failed order is ORDER_FAILED with the order.
func TestOrderWait_Failed(t *testing.T) {
	cs, g := stateServer(t)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Sequence(
		testutil.Reply(http.StatusOK, "order-status-accepted.json"),
		testutil.Reply(http.StatusOK, "order-status-failed.json")))
	e := fails(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeOrderFailed, "ended failed")
	if e.Details["orderId"] != testutil.OrderID || e.Details["status"] != "failed" || e.Details["statusReason"] != "provider refused the network" ||
		!strings.Contains(e.Hint, "emma_order_get") {
		t.Errorf("error %+v", e)
	}
	// partial_failure says that products may be running and billed.
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusOK,
		strings.Replace(string(testutil.Fixture("order-status-failed.json")), `"failed"`, `"partial_failure"`, 1)))
	e = fails(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeOrderFailed, "may be running and billed")
	if e.Details["status"] != "partial_failure" {
		t.Errorf("error %+v", e)
	}
}

func TestOrderWait_Errors(t *testing.T) {
	cs, g := stateServer(t)
	fails(t, cs, "emma_order_wait", map[string]any{"orderId": "x"}, toolerr.CodeUsage, "not a UUID")
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_order_wait", Arguments: map[string]any{"orderId": testutil.OrderID, "timeoutSeconds": 26}}); err == nil && !res.IsError {
		t.Error("timeoutSeconds 26 accepted")
	}
	// A 404 is read twice (order fulfilment may not know a fresh order yet).
	gone := "00000000-0000-4000-8000-0000000009ae"
	g.On("GET", "{scope}/orders/"+gone, testutil.Reply(http.StatusNotFound, `{"code":"NOT_FOUND","message":"Order not found"}`))
	fails(t, cs, "emma_order_wait", map[string]any{"orderId": gone}, toolerr.CodeNotFound, "Order not found")
	if n := len(g.Requests("GET", "{scope}/orders/"+gone)); n != 2 {
		t.Errorf("%d reads of an unknown order, want 2", n)
	}
	// Four unanswered reads in a row end the wait.
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusBadGateway, `{"code":"BAD_GATEWAY","message":"upstream"}`))
	fails(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeUnknown, "upstream")
	// A refusal ends it at once.
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusForbidden, `{"code":"FORBIDDEN","message":"no"}`))
	fails(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeAuth, "no")
	// accept_failed long after the order was placed has stalled.
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Reply(http.StatusOK,
		strings.Replace(string(testutil.Fixture("order-status-failed.json")), `"failed"`, `"accept_failed"`, 1)))
	e := fails(t, cs, "emma_order_wait", map[string]any{"orderId": testutil.OrderID}, toolerr.CodeTimeout, "do not order again")
	if e.Details["reason"] != "ORDER_ACCEPT_STALLED" || e.Details["status"] != "accept_failed" {
		t.Errorf("error %+v", e)
	}
}

// TestState_NoCredentials: every state tool fails AUTH, through the same
// outputSchema, before calling the API.
func TestState_NoCredentials(t *testing.T) {
	g := testutil.NewGateway(t)
	g.State()
	cs := connect(t, New(serviceApp(g, ""), Options{}))
	args := map[string]map[string]any{
		"emma_plan_get": {"planId": testutil.PlanID}, "emma_preset_get": {"presetId": testutil.PresetID},
		"emma_instance_get": {"instanceId": testutil.VMID}, "emma_order_get": {"orderId": testutil.OrderID},
		"emma_order_wait": {"orderId": testutil.OrderID},
	}
	for _, name := range stateTools {
		fails(t, cs, name, args[name], toolerr.CodeAuth, "no credentials")
	}
	if g.Issues.Load() != 0 {
		t.Error("a token was asked for")
	}
}

func TestNames(t *testing.T) {
	if got := names([]string{"a", "b", "c", "d", "e", "f"}); got != "a, b, c, d, e, …" {
		t.Errorf("names %q", got)
	}
	if got := names(nil); got != "" {
		t.Errorf("names %q", got)
	}
}

func TestPresetGet_NotDeployable(t *testing.T) {
	cs, g := stateServer(t)
	g.On("GET", "/v2/presets/"+testutil.PresetID, testutil.Reply(http.StatusOK,
		strings.NewReplacer(`"isDeployable": true`, `"isDeployable": false`, `"undeployableReason": null`, `"undeployableReason": "CATALOG_DRIFT"`).
			Replace(string(testutil.Fixture("preset.json")))))
	var out PresetInfo
	if line := ok(t, cs, "emma_preset_get", map[string]any{"presetId": testutil.PresetID}, &out); !strings.Contains(line, " · not deployable (CATALOG_DRIFT) · ") {
		t.Errorf("summary %q", line)
	}
	g.On("GET", "/v2/presets", testutil.Reply(http.StatusOK, `{"content":null,"empty":true,"first":true,"last":true,"number":0,"numberOfElements":0,"size":20,"totalElements":0,"totalPages":0}`))
	var list PresetList
	if line := ok(t, cs, "emma_presets_list", nil, &list); list.Items == nil || line != "0 of 0 presets: " {
		t.Errorf("empty: %q", line)
	}
}
