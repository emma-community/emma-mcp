package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"

	"github.com/emma-community/emma-mcp/internal/testutil"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// writeTools are the tools --read-only hides (README, Tools).
var writeTools = []string{"emma_plan_create", "emma_plan_order", "emma_plan_delete", "emma_preset_create",
	"emma_preset_delete", "emma_instance_action", "emma_instance_delete"}

var unavailable = testutil.Reply(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","message":"broker unavailable"}`)

// writeServer is a client of a server on a fake gateway with the state and
// write routes.
func writeServer(t *testing.T) (*mcp.ClientSession, *testutil.Gateway) {
	t.Helper()
	g := testutil.NewGateway(t)
	g.State()
	g.Writes()
	return connect(t, New(serviceApp(g, testutil.ClientSecret), Options{wait: fastWait})), g
}

// planFile is the CLI's recorded plan file of one network line
// (testdata/planfile-network.json), as a tool argument.
func planFile(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(testutil.Fixture("planfile-network.json"), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// presetFile is the CLI's preset file of one network line
// (testdata/preset-network.yaml), as a tool argument.
func presetFile(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(testutil.Fixture("preset-network.yaml"), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestListTools_Writes(t *testing.T) {
	cs, g := writeServer(t)
	byName := map[string]*mcp.Tool{}
	for _, tl := range listTools(t, cs) {
		byName[tl.Name] = tl
	}
	if len(byName) != 24 {
		t.Errorf("%d tools, want 24", len(byName))
	}
	type want struct {
		readOnly, idempotent bool
		destructive          *bool // nil: unset, the spec's default (true)
		inputs, required     []string
		outputs              []string
	}
	planOrderKey := []string{"planId", "projectionToken", "idempotencyKey"}
	wants := map[string]want{
		"emma_plan_check":  {readOnly: true, idempotent: true, inputs: []string{"plan"}, required: []string{"plan"}, outputs: []string{"plan"}},
		"emma_plan_create": {destructive: new(false), inputs: []string{"plan"}, required: []string{"plan"}, outputs: []string{"plan"}},
		"emma_plan_order": {inputs: planOrderKey, required: []string{"planId", "projectionToken"},
			outputs: []string{"order"}},
		"emma_plan_delete": {destructive: new(true), idempotent: true, inputs: []string{"planId"}, required: []string{"planId"},
			outputs: []string{"planId", "deleted"}},
		"emma_preset_create": {destructive: new(false), inputs: []string{"preset"}, required: []string{"preset"}, outputs: []string{"preset"}},
		"emma_preset_delete": {destructive: new(true), idempotent: true, inputs: []string{"presetId"}, required: []string{"presetId"},
			outputs: []string{"presetId", "deleted"}},
		"emma_instance_action": {destructive: new(false), inputs: []string{"instanceId", "action", "idempotencyKey"},
			required: []string{"instanceId", "action"}, outputs: []string{"action", "order"}},
		"emma_instance_delete": {destructive: new(true), inputs: []string{"instanceId", "idempotencyKey"},
			required: []string{"instanceId"}, outputs: []string{"action", "order"}},
	}
	type schema struct {
		Properties map[string]struct {
			Type     any      `json:"type"`
			Enum     []string `json:"enum"`
			Required []string `json:"required"`
		} `json:"properties"`
		Required []string `json:"required"`
		AnyOf    []struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"anyOf"`
	}
	for name, w := range wants {
		tl := byName[name]
		if tl == nil {
			t.Fatalf("no tool %s", name)
		}
		a := tl.Annotations
		if a == nil || a.ReadOnlyHint != w.readOnly || a.IdempotentHint != w.idempotent || a.OpenWorldHint == nil || !*a.OpenWorldHint ||
			(w.destructive == nil) != (a.DestructiveHint == nil) || (w.destructive != nil && *w.destructive != *a.DestructiveHint) {
			t.Errorf("%s: annotations %+v", name, a)
		}
		var in, out schema
		decode(t, tl.InputSchema, &in)
		decode(t, tl.OutputSchema, &out)
		if len(in.Properties) != len(w.inputs) {
			t.Errorf("%s: input properties %v", name, in.Properties)
		}
		for _, p := range w.inputs {
			if _, ok := in.Properties[p]; !ok {
				t.Errorf("%s: input lacks %s", name, p)
			}
		}
		if !slices.Equal(in.Required, w.required) {
			t.Errorf("%s: required %v, want %v", name, in.Required, w.required)
		}
		if len(out.AnyOf) != 2 {
			t.Fatalf("%s: outputSchema %+v", name, out)
		}
		for _, p := range w.outputs {
			if _, ok := out.AnyOf[0].Properties[p]; !ok {
				t.Errorf("%s: output lacks %s", name, p)
			}
		}
	}
	var act schema
	decode(t, byName["emma_instance_action"].InputSchema, &act)
	if !slices.Equal(act.Properties["action"].Enum, []string{"pause", "resume", "reboot"}) {
		t.Errorf("action enum %v", act.Properties["action"].Enum)
	}
	var check schema
	decode(t, byName["emma_plan_check"].InputSchema, &check)
	if p := check.Properties["plan"]; p.Type != "object" || !slices.Equal(p.Required, []string{"name", "products"}) {
		t.Errorf("plan schema %+v", p)
	}
	if d := byName["emma_plan_order"].Description; !strings.HasPrefix(d, "PAID") {
		t.Errorf("emma_plan_order does not say it is paid: %q", d)
	}
	if g.Issues.Load() != 0 {
		t.Error("listing the tools called the API")
	}
}

// TestReadOnly_HidesTheWrites: --read-only lists the 16 reads and
// emma_plan_check, and a hidden tool cannot be called.
func TestReadOnly_HidesTheWrites(t *testing.T) {
	g := testutil.NewGateway(t)
	g.State()
	g.Writes()
	cs := connect(t, New(serviceApp(g, testutil.ClientSecret), Options{ReadOnly: true}))
	var listed []string
	for _, tl := range listTools(t, cs) {
		listed = append(listed, tl.Name)
	}
	if len(listed) != 17 || !slices.Contains(listed, "emma_plan_check") {
		t.Errorf("read-only lists %d tools: %v", len(listed), listed)
	}
	for _, w := range writeTools {
		if slices.Contains(listed, w) {
			t.Errorf("read-only lists %s", w)
		}
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: w, Arguments: map[string]any{}})
		if err == nil && !res.IsError {
			t.Errorf("%s: a hidden tool answered %+v", w, res)
		}
	}
	if n := len(g.Requests("POST", "{scope}/orders")) + len(g.Requests("POST", "{scope}/deployment-plans")); n != 0 {
		t.Errorf("%d writes reached the API", n)
	}
}

func TestPlanCheck(t *testing.T) {
	cs, g := writeServer(t)
	var out struct {
		Plan struct {
			Name         string `json:"name"`
			IsExecutable bool   `json:"isExecutable"`
		} `json:"plan"`
	}
	line := ok(t, cs, "emma_plan_check", map[string]any{"plan": planFile(t)}, &out)
	if !out.Plan.IsExecutable || !strings.HasPrefix(line, "Plan check (sdk-b4-live)") || !strings.Contains(line, "/month") ||
		!strings.HasSuffix(line, "orderable · not saved") {
		t.Errorf("check %+v, summary %q", out.Plan, line)
	}
	// The map form of attributes, as emma_product_template writes it,
	// becomes the SDK's list; the line gets an ephemeralId and CREATE.
	ok(t, cs, "emma_plan_check", map[string]any{"plan": map[string]any{"name": "n",
		"products": []any{map[string]any{"productKey": "network", "attributes": map[string]any{"name": "net", "mtu": 1500}}}}}, &out)
	reqs := g.Requests("POST", "{scope}/deployment-plan-checks")
	if len(reqs) != 2 {
		t.Fatalf("%d checks", len(reqs))
	}
	var sent struct {
		Products []struct {
			EphemeralID   string `json:"ephemeralId"`
			OperationType string `json:"operationType"`
			Attributes    []struct {
				AttributeKey string `json:"attributeKey"`
				Value        any    `json:"value"`
			} `json:"attributes"`
		} `json:"products"`
	}
	if err := json.Unmarshal([]byte(reqs[1].Body), &sent); err != nil {
		t.Fatal(err)
	}
	l := sent.Products[0]
	if _, err := uuid.Parse(l.EphemeralID); err != nil || l.OperationType != "CREATE" || len(l.Attributes) != 2 ||
		l.Attributes[0].AttributeKey != "mtu" || l.Attributes[0].Value != float64(1500) {
		t.Errorf("sent %+v", l)
	}
	if len(g.Requests("POST", "{scope}/deployment-plans")) != 0 {
		t.Error("a check saved a plan")
	}
}

func TestPlanCheck_Errors(t *testing.T) {
	cs, g := writeServer(t)
	line := func(extra map[string]any) map[string]any {
		l := map[string]any{"productKey": "network", "attributes": map[string]any{"name": "net"}}
		for k, v := range extra {
			l[k] = v
		}
		return map[string]any{"plan": map[string]any{"name": "n", "products": []any{l}}}
	}
	placeholder := line(map[string]any{"attributes": map[string]any{"cidr": "<required: string>"}})
	fails(t, cs, "emma_plan_check", placeholder, toolerr.CodeUsage, `products[0].attributes.cidr is still the placeholder "<required: string>"`)
	fails(t, cs, "emma_plan_check", line(map[string]any{"bogus": 1}), toolerr.CodeUsage, `unknown field "bogus"`)
	fails(t, cs, "emma_plan_check", line(map[string]any{"ProductKey": "x"}), toolerr.CodeUsage, `"ProductKey" must be written "productKey"`)
	fails(t, cs, "emma_plan_check", line(map[string]any{"ephemeralId": ""}), toolerr.CodeUsage, "products[0].ephemeralId is empty")
	fails(t, cs, "emma_plan_check", line(map[string]any{"operationType": " "}), toolerr.CodeUsage, "products[0].operationType is empty")
	fails(t, cs, "emma_plan_check", map[string]any{"plan": map[string]any{"name": " ", "products": []any{map[string]any{"productKey": "x"}}}},
		toolerr.CodeUsage, "name is required")
	fails(t, cs, "emma_plan_check", map[string]any{"plan": map[string]any{"name": "n", "products": []any{map[string]any{"productKey": ""}}}},
		toolerr.CodeUsage, "products[0].productKey is required")
	if n := len(g.Requests("POST", "{scope}/deployment-plan-checks")); n != 0 {
		t.Errorf("%d invalid plans were sent", n)
	}
	g.On("POST", "{scope}/deployment-plan-checks", testutil.Reply(http.StatusUnprocessableEntity,
		`{"code":"VALIDATION_FAILED","message":"unknown product"}`))
	fails(t, cs, "emma_plan_check", line(nil), "VALIDATION_FAILED", "unknown product")
}

func TestPlanCreate(t *testing.T) {
	cs, g := writeServer(t)
	var out struct {
		Plan struct {
			PlanID          string  `json:"planId"`
			ProjectionToken *string `json:"projectionToken"`
		} `json:"plan"`
	}
	line := ok(t, cs, "emma_plan_create", map[string]any{"plan": planFile(t)}, &out)
	if out.Plan.PlanID != testutil.PlanID || out.Plan.ProjectionToken == nil || *out.Plan.ProjectionToken != testutil.PlanToken {
		t.Errorf("plan %+v", out.Plan)
	}
	if !strings.HasPrefix(line, "Saved plan "+testutil.PlanID) || !strings.Contains(line, "emma_plan_order") {
		t.Errorf("summary %q", line)
	}
	reqs := g.Requests("POST", "{scope}/deployment-plans")
	if len(reqs) != 1 || reqs[0].Key == "" || !strings.Contains(reqs[0].Body, `"ephemeralId":"00000000-0000-4000-8000-0000000000f1"`) {
		t.Errorf("requests %+v", reqs)
	}
}

func TestPlanCreate_Errors(t *testing.T) {
	cs, g := writeServer(t)
	fails(t, cs, "emma_plan_create", map[string]any{"plan": map[string]any{"name": "n",
		"products": []any{map[string]any{"productKey": "subnet", "attributes": map[string]any{"cidr": "<required: string>"}}}}},
		toolerr.CodeUsage, "is still the placeholder")
	// A plan the input schema refuses never reaches the tool.
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_plan_create",
		Arguments: map[string]any{"plan": map[string]any{"name": "n", "products": []any{}}}})
	if err == nil && !res.IsError {
		t.Errorf("an empty plan answered %+v", res)
	}
	if n := len(g.Requests("POST", "{scope}/deployment-plans")); n != 0 {
		t.Errorf("%d invalid plans sent", n)
	}
	// No answer to the create nor its replay: the plan may exist.
	g.On("POST", "{scope}/deployment-plans", unavailable)
	e := fails(t, cs, "emma_plan_create", map[string]any{"plan": planFile(t)}, toolerr.CodeUnknown, "emma_plans_list")
	reqs := g.Requests("POST", "{scope}/deployment-plans")
	if len(reqs) != 2 || reqs[0].Key != reqs[1].Key || e.Details["idempotencyKey"] != reqs[0].Key {
		t.Errorf("error %+v, requests %+v", e, reqs)
	}
}

// orderArgs are emma_plan_order's arguments for PlanID.
func orderArgs(token, key string) map[string]any {
	a := map[string]any{"planId": testutil.PlanID, "projectionToken": token}
	if key != "" {
		a["idempotencyKey"] = key
	}
	return a
}

func TestPlanOrder(t *testing.T) {
	cs, g := writeServer(t)
	var out struct {
		Order struct {
			OrderID string `json:"orderId"`
			Status  string `json:"status"`
		} `json:"order"`
	}
	line := ok(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, ""), &out)
	if out.Order.OrderID != testutil.OrderID || out.Order.Status != "ACCEPTED" {
		t.Errorf("order %+v", out.Order)
	}
	if want := "Order " + testutil.OrderID + " ACCEPTED · 1 instances: " + testutil.NetworkID + " CREATE from plan " + testutil.PlanID +
		" · follow it with emma_order_wait; do not order again"; line != want {
		t.Errorf("summary\n got %q\nwant %q", line, want)
	}
	reqs := g.Requests("POST", "{scope}/orders")
	if len(reqs) != 1 || reqs[0].Key == "" ||
		!strings.Contains(reqs[0].Body, `"expectedProjectionToken":"`+testutil.PlanToken+`"`) {
		t.Errorf("requests %+v", reqs)
	}
	if len(g.Requests("GET", "{scope}/deployment-plans/"+testutil.PlanID)) != 1 {
		t.Error("the plan was not read before the order")
	}
}

// TestPlanOrder_StaleToken: a token that is not the plan's is refused
// before anything is ordered, with the plan as it is.
func TestPlanOrder_StaleToken(t *testing.T) {
	cs, g := writeServer(t)
	e := fails(t, cs, "emma_plan_order", orderArgs("fixture-token-v0", ""), toolerr.CodePlanChanged, "nothing was ordered")
	var plan struct {
		ProjectionToken string `json:"projectionToken"`
	}
	decode(t, e.Details["plan"], &plan)
	if plan.ProjectionToken != testutil.PlanToken || e.Details["planId"] != testutil.PlanID || !strings.Contains(e.Hint, "projectionToken") {
		t.Errorf("error %+v", e)
	}
	if n := len(g.Requests("POST", "{scope}/orders")); n != 0 {
		t.Errorf("%d orders sent", n)
	}
}

// TestPlanOrder_PlanChanged: the broker's 409 (the plan changed between the
// read and the order) is PLAN_CHANGED with the plan it sent, or, when it
// sent none, the plan read again.
func TestPlanOrder_PlanChanged(t *testing.T) {
	cs, g := writeServer(t)
	g.On("POST", "{scope}/orders", testutil.PlanChanged("plan-changed.json"))
	e := fails(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, ""), toolerr.CodePlanChanged, "the plan changed since it was confirmed")
	var plan struct {
		ProjectionToken string `json:"projectionToken"`
	}
	decode(t, e.Details["plan"], &plan)
	if plan.ProjectionToken != testutil.ChangedPlanToken {
		t.Errorf("details.plan %+v", plan)
	}
	if n := len(g.Requests("POST", "{scope}/orders")); n != 1 {
		t.Errorf("%d orders sent: a changed plan is never ordered again", n)
	}

	g.On("POST", "{scope}/orders", testutil.Reply(http.StatusConflict,
		`{"code":"CONFLICT","message":"reconfirm","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM"}}`))
	e = fails(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, ""), toolerr.CodePlanChanged, "reconfirm")
	decode(t, e.Details["plan"], &plan)
	if plan.ProjectionToken != testutil.PlanToken {
		t.Errorf("details.plan read again %+v", plan)
	}

	// Under a key of the caller's, the refusal says to use a new key; a
	// plan that cannot be read again joins the read's error.
	key := uuid.NewString()
	fails(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, key), toolerr.CodePlanChanged, "new idempotencyKey")
	g.On("GET", "{scope}/deployment-plans/"+testutil.PlanID, unavailable)
	g.On("POST", "{scope}/orders", testutil.Reply(http.StatusConflict,
		`{"code":"CONFLICT","message":"reconfirm","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM"}}`))
	fails(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, key), "CONFLICT", "broker unavailable")
}

func TestPlanOrder_NotExecutable(t *testing.T) {
	cs, g := writeServer(t)
	e := fails(t, cs, "emma_plan_order", map[string]any{"planId": testutil.BlockedPlanID, "projectionToken": "t"},
		toolerr.CodePlanNotExecutable, "2 blockers")
	blockers, _ := e.Details["blockers"].([]any)
	if e.Details["planId"] != testutil.BlockedPlanID || len(blockers) != 2 {
		t.Errorf("error %+v", e)
	}
	if n := len(g.Requests("POST", "{scope}/orders")); n != 0 {
		t.Errorf("%d orders sent", n)
	}
}

// TestPlanOrder_Uncertain: an order with no answer, even to its replay, is
// UNKNOWN with the key, the plan id and the token; calling again with the
// key replays it, and the broker answers the order it placed, not a second.
func TestPlanOrder_Uncertain(t *testing.T) {
	cs, g := writeServer(t)
	g.On("POST", "{scope}/orders", unavailable)
	e := fails(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, ""), toolerr.CodeUnknown, "do not order again with a new key")
	reqs := g.Requests("POST", "{scope}/orders")
	key, _ := e.Details["idempotencyKey"].(string)
	if len(reqs) != 2 || reqs[0].Key != key || reqs[1].Key != key || e.Details["planId"] != testutil.PlanID ||
		e.Details["projectionToken"] != testutil.PlanToken || e.Details["outcome"] != "emma: the write outcome is unknown" ||
		!strings.Contains(e.Hint, "emma_orders_list") || !strings.Contains(e.Hint, "idempotencyKey") {
		t.Fatalf("error %+v, requests %+v", e, reqs)
	}

	// The order went through after all: the replay under the key is
	// answered from the broker's receipt, without reading the plan (an
	// ordered plan may be gone).
	g.Writes()
	g.On("GET", "{scope}/deployment-plans/"+testutil.PlanID, testutil.Reply(http.StatusNotFound, "plan-gone.json"))
	var first, again struct {
		Order struct {
			OrderID string `json:"orderId"`
		} `json:"order"`
	}
	ok(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, key), &first)
	ok(t, cs, "emma_plan_order", orderArgs(testutil.PlanToken, key), &again)
	if first.Order.OrderID != testutil.OrderID || again.Order.OrderID != first.Order.OrderID {
		t.Errorf("orders %s, %s", first.Order.OrderID, again.Order.OrderID)
	}
	reqs = g.Requests("POST", "{scope}/orders")[2:]
	if len(reqs) != 2 || reqs[0].Key != key || reqs[1].Key != key {
		t.Errorf("replays %+v", reqs)
	}
	if n := len(g.Requests("GET", "{scope}/deployment-plans/"+testutil.PlanID)); n != 1 {
		t.Errorf("the plan was read %d times; a replay reads it never", n)
	}
	// The same key with another token is another request: the broker
	// refuses it.
	fails(t, cs, "emma_plan_order", orderArgs(testutil.ChangedPlanToken, key), "CONFLICT", "different request body")
}

func TestPlanOrder_Errors(t *testing.T) {
	cs, g := writeServer(t)
	fails(t, cs, "emma_plan_order", map[string]any{"planId": "x", "projectionToken": "t"}, toolerr.CodeUsage, `planId "x" is not a UUID`)
	fails(t, cs, "emma_plan_order", orderArgs(" ", ""), toolerr.CodeUsage, "projectionToken is empty")
	fails(t, cs, "emma_plan_order", orderArgs("t", "k"), toolerr.CodeUsage, `idempotencyKey "k" is not a UUID`)
	fails(t, cs, "emma_plan_order", orderArgs("t", uuid.Nil.String()), toolerr.CodeUsage, "is not a UUID")
	fails(t, cs, "emma_plan_order", map[string]any{"planId": testutil.GoneID, "projectionToken": "t"}, toolerr.CodeNotFound, "not found")
	if n := len(g.Requests("POST", "{scope}/orders")); n != 0 {
		t.Errorf("%d orders sent", n)
	}
}

func TestPlanDelete(t *testing.T) {
	cs, g := writeServer(t)
	var out PlanDeleted
	line := ok(t, cs, "emma_plan_delete", map[string]any{"planId": testutil.PlanID}, &out)
	if out.PlanID != testutil.PlanID || !out.Deleted || line != "Deleted plan "+testutil.PlanID {
		t.Errorf("out %+v, summary %q", out, line)
	}
	fails(t, cs, "emma_plan_delete", map[string]any{"planId": testutil.GoneID}, toolerr.CodeNotFound, "not found")
	fails(t, cs, "emma_plan_delete", map[string]any{"planId": "x"}, toolerr.CodeUsage, "not a UUID")
	g.On("DELETE", "{scope}/deployment-plans/"+testutil.PlanID, unavailable)
	e := fails(t, cs, "emma_plan_delete", map[string]any{"planId": testutil.PlanID}, toolerr.CodeUnknown, "emma_plan_get")
	if e.Details["reason"] != "OUTCOME_UNKNOWN" || e.Details["planId"] != testutil.PlanID {
		t.Errorf("error %+v", e)
	}
	// 429 was refused before it ran: nothing was written.
	g.On("DELETE", "{scope}/deployment-plans/"+testutil.PlanID, testutil.Reply(http.StatusTooManyRequests, `{"code":"TOO_MANY","message":"slow down"}`))
	e = fails(t, cs, "emma_plan_delete", map[string]any{"planId": testutil.PlanID}, toolerr.CodeUnknown, "slow down")
	if e.Details["planId"] != nil {
		t.Errorf("error %+v", e)
	}
}

func TestPresetCreate(t *testing.T) {
	cs, g := writeServer(t)
	var out struct {
		Preset struct {
			PresetID string `json:"presetId"`
		} `json:"preset"`
	}
	line := ok(t, cs, "emma_preset_create", map[string]any{"preset": presetFile(t)}, &out)
	if out.Preset.PresetID != testutil.CreatedPresetID || !strings.HasPrefix(line, "Saved preset "+testutil.CreatedPresetID+" cli-preset") {
		t.Errorf("out %+v, summary %q", out, line)
	}
	reqs := g.Requests("POST", "/v2/presets")
	var sent struct {
		ScopeLevel string `json:"scopeLevel"`
		ScopeID    string `json:"scopeId"`
		Definition struct {
			Products []struct {
				EphemeralID string `json:"ephemeralId"`
			} `json:"products"`
		} `json:"definition"`
	}
	if len(reqs) != 1 || reqs[0].Key == "" || json.Unmarshal([]byte(reqs[0].Body), &sent) != nil {
		t.Fatalf("requests %+v", reqs)
	}
	if id, err := uuid.Parse(sent.Definition.Products[0].EphemeralID); sent.ScopeLevel != "PROJECT" || sent.ScopeID != g.Project.String() ||
		err != nil || id == uuid.Nil {
		t.Errorf("sent %+v", sent)
	}
	// A scope given is kept.
	doc := presetFile(t)
	doc["scopeLevel"], doc["scopeId"] = "PROJECT_GROUP", g.Group.String()
	ok(t, cs, "emma_preset_create", map[string]any{"preset": doc}, &out)
	if body := g.Requests("POST", "/v2/presets")[1].Body; !strings.Contains(body, `"scopeId":"`+g.Group.String()+`"`) {
		t.Errorf("sent %s", body)
	}
}

func TestPresetCreate_Errors(t *testing.T) {
	cs, g := writeServer(t)
	// The CLI's typo (testdata/presets/typo.yaml): a field the SDK lacks.
	doc := presetFile(t)
	doc["definition"].(map[string]any)["products"].([]any)[0].(map[string]any)["nodeVersion"] = 3
	fails(t, cs, "emma_preset_create", map[string]any{"preset": doc}, toolerr.CodeUsage,
		`unknown field "definition.products[0].nodeVersion"`)
	doc = presetFile(t)
	doc["PresetKey"] = doc["presetKey"]
	fails(t, cs, "emma_preset_create", map[string]any{"preset": doc}, toolerr.CodeUsage, `"PresetKey" must be written "presetKey"`)
	doc = presetFile(t)
	doc["parentPresetId"] = "x"
	fails(t, cs, "emma_preset_create", map[string]any{"preset": doc}, toolerr.CodeUsage, "preset:")
	if n := len(g.Requests("POST", "/v2/presets")); n != 0 {
		t.Errorf("%d invalid presets sent", n)
	}
	// No answer to the create nor its replay: the preset may exist.
	g.On("POST", "/v2/presets", unavailable)
	e := fails(t, cs, "emma_preset_create", map[string]any{"preset": presetFile(t)}, toolerr.CodeUnknown, "emma_presets_list")
	if e.Details["presetKey"] != "cli-preset" || e.Details["idempotencyKey"] == nil {
		t.Errorf("error %+v", e)
	}
	g.On("POST", "/v2/presets", testutil.Reply(http.StatusConflict,
		`{"code":"CONFLICT","message":"preset key exists","details":{"reason":"ERR_PRESET_KEY_EXISTS"}}`))
	fails(t, cs, "emma_preset_create", map[string]any{"preset": presetFile(t)}, "CONFLICT", "preset key exists")
}

func TestPresetDelete(t *testing.T) {
	cs, g := writeServer(t)
	var out PresetDeleted
	line := ok(t, cs, "emma_preset_delete", map[string]any{"presetId": testutil.PresetID}, &out)
	if out.PresetID != testutil.PresetID || !out.Deleted || line != "Deleted preset "+testutil.PresetID {
		t.Errorf("out %+v, summary %q", out, line)
	}
	fails(t, cs, "emma_preset_delete", map[string]any{"presetId": testutil.GoneID}, toolerr.CodeNotFound, "not found")
	fails(t, cs, "emma_preset_delete", map[string]any{"presetId": "x"}, toolerr.CodeUsage, "not a UUID")
	g.On("DELETE", "/v2/presets/"+testutil.PresetID, unavailable)
	e := fails(t, cs, "emma_preset_delete", map[string]any{"presetId": testutil.PresetID}, toolerr.CodeUnknown, "emma_preset_get")
	if e.Details["presetId"] != testutil.PresetID {
		t.Errorf("error %+v", e)
	}
}

// instanceOrder is the structuredContent of the instance writes.
type instanceOrder struct {
	Action string `json:"action"`
	Order  struct {
		OrderID string `json:"orderId"`
	} `json:"order"`
}

func TestInstanceAction(t *testing.T) {
	cs, g := writeServer(t)
	for i, action := range []string{"pause", "resume", "reboot"} {
		var out instanceOrder
		line := ok(t, cs, "emma_instance_action", map[string]any{"instanceId": testutil.VMID, "action": action}, &out)
		if out.Action != strings.ToUpper(action) || out.Order.OrderID != testutil.OperateOrderID ||
			!strings.Contains(line, "("+action+") · follow it with emma_order_wait") {
			t.Errorf("%s: out %+v, summary %q", action, out, line)
		}
		reqs := g.Requests("POST", "{scope}/orders")
		if len(reqs) != i+1 || reqs[i].Key == "" ||
			!strings.Contains(reqs[i].Body, `"operationType":"`+strings.ToUpper(action)+`"`) ||
			!strings.Contains(reqs[i].Body, `"productInstanceId":"`+testutil.VMID+`"`) {
			t.Errorf("%s: requests %+v", action, reqs)
		}
	}
}

func TestInstanceAction_Errors(t *testing.T) {
	cs, g := writeServer(t)
	fails(t, cs, "emma_instance_action", map[string]any{"instanceId": "x", "action": "pause"}, toolerr.CodeUsage, "not a UUID")
	fails(t, cs, "emma_instance_action", map[string]any{"instanceId": testutil.VMID, "action": "pause", "idempotencyKey": "k"},
		toolerr.CodeUsage, "idempotencyKey")
	e := fails(t, cs, "emma_instance_action", map[string]any{"instanceId": testutil.GoneID, "action": "pause"},
		toolerr.CodeNotFound, "nothing was ordered")
	if e.Details["status"] != float64(http.StatusNotFound) {
		t.Errorf("error %+v", e)
	}
	// An action outside the enum is refused by the input schema.
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "emma_instance_action",
		Arguments: map[string]any{"instanceId": testutil.VMID, "action": "explode"}})
	if err == nil && !res.IsError {
		t.Errorf("action explode answered %+v", res)
	}
	if n := len(g.Requests("POST", "{scope}/orders")); n != 0 {
		t.Errorf("%d orders sent", n)
	}
	// The handler's own check, for a caller that bypasses the schema.
	r, _, _ := tools{}.handleInstanceAction(t.Context(), nil, instanceActionInput{InstanceID: testutil.VMID, Action: "explode"})
	if !r.IsError {
		t.Error("explode was not refused")
	}
}

// TestInstanceAction_Uncertain: no answer to the order nor its replay is
// UNKNOWN with the key; calling again with it places no second order.
func TestInstanceAction_Uncertain(t *testing.T) {
	cs, g := writeServer(t)
	g.On("POST", "{scope}/orders", unavailable)
	args := map[string]any{"instanceId": testutil.VMID, "action": "reboot"}
	e := fails(t, cs, "emma_instance_action", args, toolerr.CodeUnknown, "idempotency key")
	key, _ := e.Details["idempotencyKey"].(string)
	if reqs := g.Requests("POST", "{scope}/orders"); len(reqs) != 2 || reqs[1].Key != key || !strings.Contains(e.Hint, "emma_orders_list") {
		t.Fatalf("error %+v, requests %+v", e, reqs)
	}
	g.Writes()
	args["idempotencyKey"] = key
	var first, again instanceOrder
	ok(t, cs, "emma_instance_action", args, &first)
	ok(t, cs, "emma_instance_action", args, &again)
	reqs := g.Requests("POST", "{scope}/orders")[2:]
	if first.Order.OrderID != testutil.OperateOrderID || again.Order.OrderID != first.Order.OrderID ||
		len(reqs) != 2 || reqs[0].Key != key || reqs[0].Body != reqs[1].Body {
		t.Errorf("orders %+v %+v, requests %+v", first, again, reqs)
	}
}

func TestInstanceDelete(t *testing.T) {
	cs, g := writeServer(t)
	var out instanceOrder
	ok(t, cs, "emma_instance_delete", map[string]any{"instanceId": testutil.NetworkID}, &out)
	if out.Action != "DELETE" || out.Order.OrderID != testutil.DeleteOrderID {
		t.Errorf("out %+v", out)
	}
	if reqs := g.Requests("POST", "{scope}/orders"); len(reqs) != 1 || !strings.Contains(reqs[0].Body, `"operationType":"DELETE"`) {
		t.Errorf("requests %+v", reqs)
	}
	// Gone: nothing is ordered; under a key of the caller's the earlier
	// order may be what deleted it.
	fails(t, cs, "emma_instance_delete", map[string]any{"instanceId": testutil.GoneID}, toolerr.CodeNotFound, "deleted already?")
	key := uuid.NewString()
	e := fails(t, cs, "emma_instance_delete", map[string]any{"instanceId": testutil.GoneID, "idempotencyKey": key},
		toolerr.CodeNotFound, "possibly deleted by the earlier order")
	if e.Details["idempotencyKey"] != key {
		t.Errorf("error %+v", e)
	}
	if n := len(g.Requests("POST", "{scope}/orders")); n != 1 {
		t.Errorf("%d orders sent", n)
	}
}

// TestWrites_NoCredentials: every write fails AUTH before calling the API.
func TestWrites_NoCredentials(t *testing.T) {
	g := testutil.NewGateway(t)
	g.State()
	g.Writes()
	cs := connect(t, New(serviceApp(g, ""), Options{}))
	args := map[string]map[string]any{
		"emma_plan_check":      {"plan": planFile(t)},
		"emma_plan_create":     {"plan": planFile(t)},
		"emma_plan_order":      orderArgs(testutil.PlanToken, ""),
		"emma_plan_delete":     {"planId": testutil.PlanID},
		"emma_preset_create":   {"preset": presetFile(t)},
		"emma_preset_delete":   {"presetId": testutil.PresetID},
		"emma_instance_action": {"instanceId": testutil.VMID, "action": "pause"},
		"emma_instance_delete": {"instanceId": testutil.VMID},
	}
	for name, a := range args {
		fails(t, cs, name, a, toolerr.CodeAuth, "no credentials")
	}
	if g.Issues.Load() != 0 {
		t.Error("a token was asked for")
	}
}

// TestPlanCreate_Blocked: a saved plan that cannot be ordered says why, and
// a refusal of the create passes through.
func TestPlanCreate_Blocked(t *testing.T) {
	cs, g := writeServer(t)
	g.On("POST", "{scope}/deployment-plans", testutil.Reply(http.StatusCreated, "plan-blocked.json"))
	var out PlanInfo
	line := ok(t, cs, "emma_plan_create", map[string]any{"plan": planFile(t)}, &out)
	if !strings.Contains(line, "not orderable, 2 blockers: PREREQUISITE_UNSATISFIABLE subnet") || !strings.HasSuffix(line, "emma_plan_delete") {
		t.Errorf("summary %q", line)
	}
	g.On("POST", "{scope}/deployment-plans", testutil.Reply(http.StatusUnprocessableEntity,
		`{"code":"VALIDATION_FAILED","message":"unknown product"}`))
	fails(t, cs, "emma_plan_create", map[string]any{"plan": planFile(t)}, "VALIDATION_FAILED", "unknown product")
}

// vmPlan is a machine plan whose customerKey (a string attribute) is
// written as the number key.
func vmPlan(key any) map[string]any {
	return map[string]any{"plan": map[string]any{"name": "vm", "products": []any{map[string]any{
		"productKey": "virtual-machine", "attributes": map[string]any{"name": "vm", "cpuCount": 2, "customerKey": key}}}}}
}

// TestStringify_PlanTools: emma_plan_check and emma_plan_create send a
// number given for a string attribute as text, and a number attribute as a
// number, after reading the product's definition once. Copied from
// emma-cli-v3 internal/cli/stringify_test.go TestStringify_PlanCommands
// (origin/main 873f642); the CLI's apply has no tool.
func TestStringify_PlanTools(t *testing.T) {
	for _, tc := range []struct{ tool, path string }{
		{"emma_plan_check", "{scope}/deployment-plan-checks"},
		{"emma_plan_create", "{scope}/deployment-plans"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			cs, g := writeServer(t)
			g.On("GET", "/v2/products/virtual-machine", testutil.Reply(200, "product-vm.json"))
			ok(t, cs, tc.tool, vmPlan(20941), &struct{}{})
			reqs := g.Requests("POST", tc.path)
			if len(reqs) != 1 {
				t.Fatalf("%d requests to %s", len(reqs), tc.path)
			}
			if b := reqs[0].Body; !strings.Contains(b, `{"attributeKey":"customerKey","value":"20941"}`) ||
				!strings.Contains(b, `{"attributeKey":"cpuCount","value":2}`) {
				t.Errorf("body %s", b)
			}
			if n := len(g.Requests("GET", "/v2/products/virtual-machine")); n != 1 {
				t.Errorf("%d product reads, want 1", n)
			}
		})
	}
}

// TestStringify_LargeNumbers: a tool argument's number is sent as the text
// the client wrote, in plain digits: an integer past what a float64 holds
// keeps every digit, and 1e21 is not "1e+21".
func TestStringify_LargeNumbers(t *testing.T) {
	cs, g := writeServer(t)
	g.On("GET", "/v2/products/virtual-machine", testutil.Reply(200, "product-vm.json"))
	for i, c := range []struct {
		key  any
		want string
	}{
		{json.Number("12345678901234567890"), `"12345678901234567890"`},
		{1e21, `"1000000000000000000000"`},
	} {
		ok(t, cs, "emma_plan_check", vmPlan(c.key), &struct{}{})
		b := g.Requests("POST", "{scope}/deployment-plan-checks")[i].Body
		if !strings.Contains(b, `{"attributeKey":"customerKey","value":`+c.want+`}`) {
			t.Errorf("%v: body %s", c.key, b)
		}
	}
}

// TestStringify_NoDefinition: a product whose definition cannot be read is
// sent as written; the platform says what is wrong. Copied from emma-cli-v3
// internal/cli/stringify_test.go (origin/main 873f642).
func TestStringify_NoDefinition(t *testing.T) {
	cs, g := writeServer(t)
	g.On("GET", "/v2/products/virtual-machine", testutil.Reply(404, `{"code":"NOT_FOUND","message":"gone"}`))
	ok(t, cs, "emma_plan_check", vmPlan(20940), &struct{}{})
	if b := g.Requests("POST", "{scope}/deployment-plan-checks")[0].Body; !strings.Contains(b, `{"attributeKey":"customerKey","value":20940}`) {
		t.Errorf("body %s", b)
	}
}

// TestStringify_NoNumbers: a plan without numbers reads no definition.
// Copied from emma-cli-v3 internal/cli/stringify_test.go (origin/main 873f642).
func TestStringify_NoNumbers(t *testing.T) {
	cs, g := writeServer(t)
	ok(t, cs, "emma_plan_check", map[string]any{"plan": planFile(t)}, &struct{}{})
	if n := len(g.Requests("GET", "/v2/products/network")); n != 0 {
		t.Errorf("%d product reads, want 0", n)
	}
}
