package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/planfile"
	"github.com/emma-community/emma-mcp/internal/state"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// The plan check and the writes (README, Tools). emma_plan_check
// saves nothing and is read-only; every other tool here writes, so
// --read-only hides it. The logic is the CLI's, copied into internal/state
// and internal/planfile.

// writeAnnotations are the annotations of a write: never read-only, the
// platform an open world. destructive nil leaves the spec's default (true).
func writeAnnotations(destructive *bool, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: destructive, IdempotentHint: idempotent, OpenWorldHint: new(true)}
}

// planSchema is the inputSchema of a plan: the CLI's plan file, as
// emma_product_template returns it. A line may carry the SDK's other
// PlanProductWrite fields; unknown ones are refused as USAGE by the tool.
func planSchema() *jsonschema.Schema {
	str := func(d string) *jsonschema.Schema { return &jsonschema.Schema{Type: "string", Description: d} }
	line := &jsonschema.Schema{Type: "object", Required: []string{"productKey"}, Properties: map[string]*jsonschema.Schema{
		"productKey":        str("the product, for example virtual-machine"),
		"operationType":     str("CREATE (default), or an operation on productInstanceId"),
		"ephemeralId":       str("the line's id, which links name; minted when absent"),
		"productInstanceId": str("the running instance a line other than CREATE acts on"),
		"quantity":          {Type: "integer"},
		"links":             {Type: "array", Items: &jsonschema.Schema{Type: "object"}, Description: "{side, counterpartEphemeralId | counterpartProductInstanceId}"},
		"attributes":        {Types: []string{"object", "array"}, Description: "attribute key to value (or the SDK's [{attributeKey, value}]); no <required: …> placeholder left"},
	}}
	return &jsonschema.Schema{Type: "object", Required: []string{"name", "products"},
		Description: "a plan: the plan of emma_product_template with its needs filled",
		Properties: map[string]*jsonschema.Schema{
			"name":        str("the plan's name"),
			"description": str("optional"),
			"products":    {Type: "array", MinItems: new(1), Items: line},
		}}
}

// withProperty is the inferred inputSchema of In with prop replaced by s.
func withProperty[In any](prop string, s *jsonschema.Schema) *jsonschema.Schema {
	in, err := jsonschema.For[In](schemaOptions)
	if err != nil {
		panic(err)
	}
	s.Description = in.Properties[prop].Description
	in.Properties[prop] = s
	return in
}

// idempotencyKey parses an optional key: uuid.Nil when absent.
func idempotencyKey(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	key, err := uuid.Parse(strings.TrimSpace(s))
	if err != nil || key == uuid.Nil {
		return uuid.Nil, errclass.Usagef("idempotencyKey %q is not a UUID", s)
	}
	return key, nil
}

// planVerdict is "orderable", or the blockers of a plan that is not.
func planVerdict(info state.PlanInfo) string {
	if info.Executable {
		return "orderable"
	}
	bs := make([]string, 0, len(info.Blockers))
	for _, b := range info.Blockers {
		bs = append(bs, state.BlockerText(b))
	}
	return fmt.Sprintf("not orderable, %d blockers: %s", len(bs), strings.Join(bs, "; "))
}

// --- emma_plan_check

type planInput struct {
	Plan planDoc `json:"plan" jsonschema:"the plan: name and product lines with their attributes, as emma_product_template returns it with its needs filled"`
}

// planDoc is a plan argument whose numbers are read as json.Number: the
// SDK decodes a tool's arguments with float64, which keeps about 17 digits
// and writes 1e21 as 1e+21. [planfile.Request] reads them so too, and a
// number is sent, or turned into text ([stringify]), as the client wrote it.
type planDoc map[string]any

func (d *planDoc) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode((*map[string]any)(d))
}

// stringify reads the definitions of the products whose lines hold a
// number and sends as text each number given for a string attribute
// (planfile.Stringify). A definition it cannot read leaves its lines as
// they are: the platform then says what is wrong with them. Copied from
// emma-cli-v3 internal/cli/plan.go (origin/main 873f642).
func stringify(ctx context.Context, c *emma.Client, req *emma.PlanCheckRequest) {
	keys := planfile.NumberLines(*req)
	defs := make([]*emma.ProductDetail, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defs[i], _ = c.Products().Get(ctx, k)
		}()
	}
	wg.Wait()
	byKey := make(map[string]*emma.ProductDetail, len(keys))
	for i, k := range keys {
		byKey[k] = defs[i]
	}
	planfile.Stringify(req, byKey)
}

// PlanCheck is a plan as it would be.
type PlanCheck struct {
	Plan *emma.PlanCheck `json:"plan" jsonschema:"the plan as it would be: lines with the prerequisites the platform adds, projection (price in costDelta, limit verdict), blockers, open attributes and isExecutable; nothing is saved"`
}

func (t tools) planCheck() entry {
	return typed(&mcp.Tool{
		Name:  "emma_plan_check",
		Title: "Check a plan",
		Description: "Project and price a plan without saving anything (the dry run): whether it can be ordered, its monthly price, " +
			"limit verdicts, the prerequisites the platform adds, blockers and the attributes still open. Needs MANAGE. " +
			"Save it with emma_plan_create to order it.",
		InputSchema: withProperty[planInput]("plan", planSchema()),
		Annotations: readAnnotations(),
	}, t.handlePlanCheck)
}

func (t tools) handlePlanCheck(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, PlanCheck, error) {
	req, err := planfile.Request(in.Plan, uuid.New)
	if err != nil {
		return toolerr.Result(errclass.Usagef("%v", err)), PlanCheck{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanCheck{}, nil
	}
	stringify(ctx, c, &req)
	chk, err := c.Plans().Check(ctx, req)
	if err != nil {
		return toolerr.Result(err), PlanCheck{}, nil
	}
	info := state.CheckInfo(chk)
	return textResult("Plan check (%s) · %d lines · %s · limits %s · money limits %s · %s · not saved",
		chk.Name, len(chk.Products), info.Price(), info.Limits(), info.MoneyLimits(), planVerdict(info)), PlanCheck{Plan: chk}, nil
}

// --- emma_plan_create

func (t tools) planCreate() entry {
	return typed(&mcp.Tool{
		Name:  "emma_plan_create",
		Title: "Save a plan",
		Description: "Save a plan in the project and return it: id, monthly price, limit verdicts, the prerequisites the platform added, " +
			"blockers and the projectionToken that emma_plan_order takes. It orders nothing and costs nothing. Needs MANAGE.",
		InputSchema: withProperty[planInput]("plan", planSchema()),
		Annotations: writeAnnotations(new(false), false),
	}, t.handlePlanCreate)
}

func (t tools) handlePlanCreate(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, PlanInfo, error) {
	req, err := planfile.Request(in.Plan, uuid.New)
	if err != nil {
		return toolerr.Result(errclass.Usagef("%v", err)), PlanInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanInfo{}, nil
	}
	stringify(ctx, c, &req)
	p, err := c.Plans().Create(ctx, planfile.PlanRequest(req))
	if err != nil {
		return toolerr.Result(state.PlanCreateFailed(err)), PlanInfo{}, nil
	}
	info := state.PlanInfoOf(p)
	next := "order it with emma_plan_order and its projectionToken"
	if !info.Executable {
		next = "resolve the blockers and save it again; delete this one with emma_plan_delete"
	}
	return textResult("Saved plan %s (%s) · %d lines · %s · limits %s · %s · %s",
		p.PlanId, p.Name, len(p.Products), info.Price(), info.Limits(), planVerdict(info), next), PlanInfo{Plan: p}, nil
}

// --- emma_plan_order

type planOrderInput struct {
	PlanID          string `json:"planId" jsonschema:"the saved plan's id"`
	ProjectionToken string `json:"projectionToken" jsonschema:"the plan's projectionToken as you showed it (emma_plan_create, emma_plan_get)"`
	IdempotencyKey  string `json:"idempotencyKey,omitempty" jsonschema:"a UUID; only to replay an order whose outcome was UNKNOWN: pass details.idempotencyKey"`
}

// OrderPlaced is an order just placed.
type OrderPlaced struct {
	Order *emma.Order `json:"order" jsonschema:"the accepted order: orderId, status and the instances it touches with the action on each; follow it with emma_order_wait"`
}

func (t tools) planOrder() entry {
	return typed(&mcp.Tool{
		Name:  "emma_plan_order",
		Title: "Order a plan (paid)",
		Description: "PAID: order a saved plan. It provisions what the plan holds and the project is billed for it at the plan's price; " +
			"ask the user to confirm the price first. projectionToken must be the plan's as shown: a plan that changed since is " +
			"PLAN_CHANGED with details.plan (show it, then order with its new token); one that cannot be ordered is PLAN_NOT_EXECUTABLE " +
			"with details.blockers. The order is returned at once: follow it with emma_order_wait. UNKNOWN with details.idempotencyKey " +
			"means it may have been placed: check emma_orders_list, or call again with that idempotencyKey, never without it. Needs MANAGE.",
		Annotations: writeAnnotations(nil, false),
	}, t.handlePlanOrder)
}

func (t tools) handlePlanOrder(ctx context.Context, _ *mcp.CallToolRequest, in planOrderInput) (*mcp.CallToolResult, OrderPlaced, error) {
	id, err := state.ParseID("planId", in.PlanID)
	if err != nil {
		return toolerr.Result(err), OrderPlaced{}, nil
	}
	token := strings.TrimSpace(in.ProjectionToken)
	if token == "" {
		return toolerr.Result(errclass.Usagef("projectionToken is empty: take it from emma_plan_get")), OrderPlaced{}, nil
	}
	key, err := idempotencyKey(in.IdempotencyKey)
	if err != nil {
		return toolerr.Result(err), OrderPlaced{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), OrderPlaced{}, nil
	}
	if key == uuid.Nil {
		// A first order reads the plan, so that a plan that cannot be
		// ordered, or a token that is not the plan's, is refused before
		// anything is sent. A replay under a key does not: the order it
		// repeats may have consumed the plan, and the broker answers it from
		// its receipt.
		p, err := c.Plans().Get(ctx, id)
		if err != nil {
			return toolerr.Result(err), OrderPlaced{}, nil
		}
		current, err := state.Orderable(p)
		if err != nil {
			return toolerr.Result(err), OrderPlaced{}, nil
		}
		if current != token {
			return toolerr.Result(state.PlanChanged(id, p, nil)), OrderPlaced{}, nil
		}
	}
	o, err := state.PlaceOrder(ctx, c, id, token, key)
	if err != nil {
		return toolerr.Result(err), OrderPlaced{}, nil
	}
	return textResult("%s from plan %s · follow it with emma_order_wait; do not order again", placedText(o), id), OrderPlaced{Order: o}, nil
}

// placedText is "Order ID ACCEPTED · 2 instances: ID CREATE, …".
func placedText(o *emma.Order) string {
	var pis []string
	if o.ProductInstances != nil {
		for _, pi := range *o.ProductInstances {
			pis = append(pis, pi.ProductInstanceId.String()+" "+string(pi.Action))
		}
	}
	return fmt.Sprintf("Order %s %s · %d instances: %s", o.OrderId, o.Status, len(pis), names(pis))
}

// --- emma_plan_delete

type planDeleteInput struct {
	PlanID string `json:"planId" jsonschema:"the saved plan's id"`
}

// PlanDeleted is what emma_plan_delete returns.
type PlanDeleted struct {
	PlanID  string `json:"planId" jsonschema:"the deleted plan"`
	Deleted bool   `json:"deleted" jsonschema:"always true"`
}

func (t tools) planDelete() entry {
	return typed(&mcp.Tool{
		Name:  "emma_plan_delete",
		Title: "Delete a plan",
		Description: "Delete a saved plan. A plan holds no resources, so nothing else is touched; orders placed from it are kept. " +
			"A plan that is gone already is NOT_FOUND. Needs MANAGE.",
		Annotations: writeAnnotations(new(true), true),
	}, t.handlePlanDelete)
}

func (t tools) handlePlanDelete(ctx context.Context, _ *mcp.CallToolRequest, in planDeleteInput) (*mcp.CallToolResult, PlanDeleted, error) {
	id, err := state.ParseID("planId", in.PlanID)
	if err != nil {
		return toolerr.Result(err), PlanDeleted{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanDeleted{}, nil
	}
	if err := c.Plans().Delete(ctx, id); err != nil {
		return toolerr.Result(state.DeleteOutcome(err, "plan", id)), PlanDeleted{}, nil
	}
	return textResult("Deleted plan %s", id), PlanDeleted{PlanID: id.String(), Deleted: true}, nil
}

// --- emma_preset_create

type presetCreateInput struct {
	Preset map[string]any `json:"preset" jsonschema:"the preset"`
}

// presetSchema is the inputSchema of a preset: the CLI's preset file, the
// SDK's PresetRequest. Kept terse: the tool entry, whose outputSchema is
// the large Preset, must stay within the tools/list budget.
func presetSchema() *jsonschema.Schema {
	// Each node is its own schema: the schema must be a tree.
	str := func() *jsonschema.Schema { return &jsonschema.Schema{Type: "string"} }
	product := &jsonschema.Schema{Type: "object", Required: []string{"productKey", "productId", "nodeVersionIds", "scopeType"},
		Properties: map[string]*jsonschema.Schema{
			"productKey": str(), "productId": str(), "scopeType": str(),
			"nodeVersionIds": {Type: "array", Items: str()},
		}}
	return &jsonschema.Schema{Type: "object", Required: []string{"presetKey", "presetType", "name", "definition"},
		Properties: map[string]*jsonschema.Schema{
			"presetKey": str(), "name": str(), "description": str(), "scopeId": str(),
			"presetType": {Type: "string", Enum: []any{"ORDER_TEMPLATE", "WORKFLOW", "TAG_DIRECTORY"}},
			"scopeLevel": {Type: "string", Description: "default PROJECT, this project"},
			"definition": {Type: "object", Required: []string{"products"}, Properties: map[string]*jsonschema.Schema{
				"products": {Type: "array", Items: product},
			}},
		}}
}

func (t tools) presetCreate() entry {
	return typed(&mcp.Tool{
		Name:  "emma_preset_create",
		Title: "Save a preset",
		Description: "Save a new preset (an order configuration, workflow or tag directory) pinned to product versions: " +
			"productId and nodeVersionIds of emma_product_get. Without a scope it is placed in this project. presetKey is unique for good: " +
			"after UNKNOWN check emma_presets_list with that key. Orders nothing. Needs MANAGE.",
		InputSchema: withProperty[presetCreateInput]("preset", presetSchema()),
		Annotations: writeAnnotations(new(false), false),
	}, t.handlePresetCreate)
}

func (t tools) handlePresetCreate(ctx context.Context, _ *mcp.CallToolRequest, in presetCreateInput) (*mcp.CallToolResult, PresetInfo, error) {
	req, err := state.PresetRequest(in.Preset, uuid.New)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	p, err := state.CreatePreset(ctx, c, req)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	return textResult("Saved preset %s %s (%s) v%d %s · scope %s · %d products",
		p.PresetId, p.PresetKey, p.PresetType, p.VersionNo, p.VersionStatus, state.ScopeText(*p),
		len(p.Definition.Products)), PresetInfo{Preset: p}, nil
}

// --- emma_preset_delete

type presetDeleteInput struct {
	PresetID string `json:"presetId" jsonschema:"the preset's id"`
}

// PresetDeleted is what emma_preset_delete returns.
type PresetDeleted struct {
	PresetID string `json:"presetId" jsonschema:"the deleted preset"`
	Deleted  bool   `json:"deleted" jsonschema:"always true"`
}

func (t tools) presetDelete() entry {
	return typed(&mcp.Tool{
		Name:  "emma_preset_delete",
		Title: "Delete a preset",
		Description: "Delete a preset. Orders already placed from it are untouched. A preset that is gone already is NOT_FOUND. " +
			"Needs MANAGE.",
		Annotations: writeAnnotations(new(true), true),
	}, t.handlePresetDelete)
}

func (t tools) handlePresetDelete(ctx context.Context, _ *mcp.CallToolRequest, in presetDeleteInput) (*mcp.CallToolResult, PresetDeleted, error) {
	id, err := state.ParseID("presetId", in.PresetID)
	if err != nil {
		return toolerr.Result(err), PresetDeleted{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PresetDeleted{}, nil
	}
	if err := c.Presets().Delete(ctx, id); err != nil {
		return toolerr.Result(state.DeleteOutcome(err, "preset", id)), PresetDeleted{}, nil
	}
	return textResult("Deleted preset %s", id), PresetDeleted{PresetID: id.String(), Deleted: true}, nil
}

// --- emma_instance_action, emma_instance_delete

// instanceActions are the actions of emma_instance_action.
var instanceActions = map[string]emma.Action{
	"pause": emma.ActionPause, "resume": emma.ActionResume, "reboot": emma.ActionReboot,
}

type instanceActionInput struct {
	InstanceID     string `json:"instanceId" jsonschema:"the product instance's id"`
	Action         string `json:"action" jsonschema:"pause (stop a machine), resume (start it) or reboot"`
	IdempotencyKey string `json:"idempotencyKey,omitempty" jsonschema:"a UUID; only to replay an order whose outcome was UNKNOWN: pass details.idempotencyKey"`
}

type instanceDeleteInput struct {
	InstanceID     string `json:"instanceId" jsonschema:"the product instance's id"`
	IdempotencyKey string `json:"idempotencyKey,omitempty" jsonschema:"a UUID; only to replay an order whose outcome was UNKNOWN: pass details.idempotencyKey"`
}

// InstanceOrder is the order a day-2 operation placed.
type InstanceOrder struct {
	Action string      `json:"action" jsonschema:"PAUSE, RESUME, REBOOT or DELETE"`
	Order  *emma.Order `json:"order" jsonschema:"the accepted order and the instance it touches; follow it with emma_order_wait"`
}

const unknownHint = "UNKNOWN with details.idempotencyKey means it may have been placed: check emma_orders_list, " +
	"or call again with that idempotencyKey."

func (t tools) instanceAction() entry {
	in, err := jsonschema.For[instanceActionInput](schemaOptions)
	if err != nil {
		panic(err)
	}
	in.Properties["action"].Enum = []any{"pause", "resume", "reboot"}
	return typed(&mcp.Tool{
		Name:  "emma_instance_action",
		Title: "Pause, resume or reboot an instance",
		Description: "Pause (stop), resume (start) or reboot a product instance: places an order and returns it at once; " +
			"follow it with emma_order_wait, then read the machine's state with emma_instance_get. " +
			"Check emma_instance_get's operations first: an ineligible one is refused. " + unknownHint + " Needs OPERATE.",
		InputSchema: in,
		Annotations: writeAnnotations(new(false), false),
	}, t.handleInstanceAction)
}

func (t tools) handleInstanceAction(ctx context.Context, _ *mcp.CallToolRequest, in instanceActionInput) (*mcp.CallToolResult, InstanceOrder, error) {
	action, ok := instanceActions[in.Action]
	if !ok {
		return toolerr.Result(errclass.Usagef("action %q: want pause, resume or reboot", in.Action)), InstanceOrder{}, nil
	}
	return t.act(ctx, in.InstanceID, action, in.IdempotencyKey)
}

func (t tools) instanceDelete() entry {
	return typed(&mcp.Tool{
		Name:  "emma_instance_delete",
		Title: "Delete an instance",
		Description: "Delete a product instance: places a deletion order and returns it at once; follow it with emma_order_wait. " +
			"What runs on it is lost. An instance that does not exist is NOT_FOUND and nothing is ordered. " + unknownHint + " Needs MANAGE.",
		Annotations: writeAnnotations(new(true), false),
	}, t.handleInstanceDelete)
}

func (t tools) handleInstanceDelete(ctx context.Context, _ *mcp.CallToolRequest, in instanceDeleteInput) (*mcp.CallToolResult, InstanceOrder, error) {
	return t.act(ctx, in.InstanceID, emma.ActionDelete, in.IdempotencyKey)
}

func (t tools) act(ctx context.Context, instanceID string, action emma.Action, rawKey string) (*mcp.CallToolResult, InstanceOrder, error) {
	id, err := state.ParseID("instanceId", instanceID)
	if err != nil {
		return toolerr.Result(err), InstanceOrder{}, nil
	}
	key, err := idempotencyKey(rawKey)
	if err != nil {
		return toolerr.Result(err), InstanceOrder{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), InstanceOrder{}, nil
	}
	o, err := state.Act(ctx, c, id, action, key)
	if err != nil {
		return toolerr.Result(err), InstanceOrder{}, nil
	}
	return textResult("%s (%s) · follow it with emma_order_wait", placedText(o), strings.ToLower(string(action))),
		InstanceOrder{Action: string(action), Order: o}, nil
}
