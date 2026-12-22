package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/state"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// The plan, preset, instance and order reads (README, Tools):
// every one reads and is idempotent; the platform is an open world.

// Enumerations of the list filters, as the CLI's flags take them.
var (
	presetTypes      = []string{"ORDER_TEMPLATE", "WORKFLOW", "TAG_DIRECTORY"}
	presetStatuses   = []string{"DRAFT", "PUBLISHED", "DELETED"}
	instanceStatuses = []string{"PLANNED", "ACTIVE", "BUSY", "DEGRADED", "DELETING", "TERMINATED"}
	orderStages      = []string{"DEPLOYING", "DONE", "ATTENTION"}
	orderSources     = []string{"PLAN", "INVENTORY", "SCHEDULE", "REMEDIATION", "API"}
)

// enumItems makes the array property prop of s an array of these values.
func enumItems(s *jsonschema.Schema, prop string, values []string) {
	items := s.Properties[prop].Items
	items.Enum = make([]any, 0, len(values))
	for _, v := range values {
		items.Enum = append(items.Enum, v)
	}
}

// shownMax is how many items a list's summary line names.
const shownMax = 5

// names joins the first shownMax names, "…" after them.
func names(ns []string) string {
	s := strings.Join(ns[:min(len(ns), shownMax)], ", ")
	if len(ns) > shownMax {
		s += ", …"
	}
	return s
}

// pageLine is the summary of a list page: "N of T things: a, b · more with
// nextCursor".
func pageLine(n int, total int64, what string, ns []string, next string) *mcp.CallToolResult {
	more := ""
	if next != "" {
		more = " · more with nextCursor"
	}
	return textResult("%d of %d %s: %s%s", n, total, what, names(ns), more)
}

// --- emma_plans_list

type plansListInput struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"plans per page, 1–100 (default 20)"`
	Cursor string `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// PlanList is a page of saved plans.
type PlanList struct {
	Items      []emma.PlanSummary `json:"items" jsonschema:"the saved plans; planId is what emma_plan_get takes"`
	NextCursor string             `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func (t tools) plansList() entry {
	return typed(&mcp.Tool{
		Name:        "emma_plans_list",
		Title:       "List plans",
		Description: "List the deployment plans saved in this project, a page at a time: id, name, product count and last price. Read one with emma_plan_get.",
		InputSchema: listInputSchema[plansListInput](),
		Annotations: readAnnotations(),
	}, t.handlePlansList)
}

func (t tools) handlePlansList(ctx context.Context, _ *mcp.CallToolRequest, in plansListInput) (*mcp.CallToolResult, PlanList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), PlanList{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanList{}, nil
	}
	pg, err := c.Plans().List(ctx, pr)
	if err != nil {
		return toolerr.Result(err), PlanList{}, nil
	}
	out := PlanList{Items: pg.Content, NextCursor: nextCursor(pr, pg.Last, pg.TotalPages)}
	if out.Items == nil {
		out.Items = []emma.PlanSummary{}
	}
	ns := make([]string, 0, len(out.Items))
	for _, p := range out.Items {
		ns = append(ns, p.Name)
	}
	return pageLine(len(ns), int64(pg.TotalElements), "plans", ns, out.NextCursor), out, nil
}

// --- emma_plan_get

type planGetInput struct {
	PlanID string `json:"planId" jsonschema:"the plan's id (planId of emma_plans_list)"`
}

// PlanInfo is a saved plan.
type PlanInfo struct {
	Plan *emma.Plan `json:"plan" jsonschema:"the plan: lines, projection (price in costDelta, limit verdict), blockers, isExecutable and projectionToken, which ordering it needs"`
}

func (t tools) planGet() entry {
	return typed(&mcp.Tool{
		Name:  "emma_plan_get",
		Title: "Get a plan",
		Description: "Show a saved deployment plan: its lines (with the prerequisites the platform added), its monthly price, " +
			"limit verdicts, blockers, whether it can be ordered (isExecutable) and the projectionToken that ordering it takes.",
		Annotations: readAnnotations(),
	}, t.handlePlanGet)
}

func (t tools) handlePlanGet(ctx context.Context, _ *mcp.CallToolRequest, in planGetInput) (*mcp.CallToolResult, PlanInfo, error) {
	id, err := state.ParseID("planId", in.PlanID)
	if err != nil {
		return toolerr.Result(err), PlanInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PlanInfo{}, nil
	}
	p, err := c.Plans().Get(ctx, id)
	if err != nil {
		return toolerr.Result(err), PlanInfo{}, nil
	}
	info := state.PlanInfoOf(p)
	verdict := "orderable"
	if !info.Executable {
		bs := make([]string, 0, len(info.Blockers))
		for _, b := range info.Blockers {
			bs = append(bs, state.BlockerText(b))
		}
		verdict = fmt.Sprintf("not orderable, %d blockers: %s", len(bs), strings.Join(bs, "; "))
	}
	return textResult("Plan %s (%s) v%d · %d lines · %s · limits %s · money limits %s · %s",
		p.PlanId, p.Name, p.VersionNo, len(p.Products), info.Price(), info.Limits(), info.MoneyLimits(), verdict), PlanInfo{Plan: p}, nil
}

// --- emma_presets_list

type presetsListInput struct {
	Types    []string `json:"types,omitempty" jsonschema:"keep presets of these types"`
	Statuses []string `json:"statuses,omitempty" jsonschema:"keep presets with versions in these states; deleted presets only when DELETED is asked for"`
	Key      string   `json:"key,omitempty" jsonschema:"keep the preset with this presetKey"`
	Limit    int      `json:"limit,omitempty" jsonschema:"presets per page, 1–100 (default 20)"`
	Cursor   string   `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// PresetList is a page of presets.
type PresetList struct {
	Items      []emma.Preset `json:"items" jsonschema:"the presets, each at its current version with its definition"`
	NextCursor string        `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func (t tools) presetsList() entry {
	in := listInputSchema[presetsListInput]()
	enumItems(in, "types", presetTypes)
	enumItems(in, "statuses", presetStatuses)
	return typed(&mcp.Tool{
		Name:  "emma_presets_list",
		Title: "List presets",
		Description: "List the presets the server's app can see, a page at a time: saved order configurations (ORDER_TEMPLATE), " +
			"workflows (WORKFLOW) and the company's tag directory (TAG_DIRECTORY), pinned to product versions. " +
			"Deleted presets only with statuses DELETED.",
		InputSchema: in,
		Annotations: readAnnotations(),
	}, t.handlePresetsList)
}

func (t tools) handlePresetsList(ctx context.Context, _ *mcp.CallToolRequest, in presetsListInput) (*mcp.CallToolResult, PresetList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), PresetList{}, nil
	}
	f := emma.PresetFilter{Key: in.Key}
	for _, s := range in.Types {
		f.Types = append(f.Types, emma.PresetType(s))
	}
	for _, s := range in.Statuses {
		f.Statuses = append(f.Statuses, emma.PresetLifecycleStatus(s))
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PresetList{}, nil
	}
	pg, err := c.Presets().List(ctx, f, pr)
	if err != nil {
		return toolerr.Result(err), PresetList{}, nil
	}
	out := PresetList{Items: pg.Content, NextCursor: nextCursor(pr, &pg.Last, pg.TotalPages)}
	if out.Items == nil {
		out.Items = []emma.Preset{}
	}
	ns := make([]string, 0, len(out.Items))
	for _, p := range out.Items {
		ns = append(ns, p.PresetKey)
	}
	return pageLine(len(ns), int64(pg.TotalElements), "presets", ns, out.NextCursor), out, nil
}

// --- emma_preset_get

type presetGetInput struct {
	PresetID string `json:"presetId" jsonschema:"the preset's id (presetId of emma_presets_list)"`
}

// PresetInfo is a preset.
type PresetInfo struct {
	Preset *emma.Preset `json:"preset" jsonschema:"the preset at its current version, with its definition"`
}

func (t tools) presetGet() entry {
	return typed(&mcp.Tool{
		Name:        "emma_preset_get",
		Title:       "Get a preset",
		Description: "Show a preset at its current version: key, type, scope, whether it can be deployed and its definition (the product lines it pins).",
		Annotations: readAnnotations(),
	}, t.handlePresetGet)
}

func (t tools) handlePresetGet(ctx context.Context, _ *mcp.CallToolRequest, in presetGetInput) (*mcp.CallToolResult, PresetInfo, error) {
	id, err := state.ParseID("presetId", in.PresetID)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	p, err := c.Presets().Get(ctx, id)
	if err != nil {
		return toolerr.Result(err), PresetInfo{}, nil
	}
	deployable := "deployable"
	if !p.IsDeployable {
		deployable = "not deployable"
		if p.UndeployableReason != nil {
			deployable += " (" + string(*p.UndeployableReason) + ")"
		}
	}
	return textResult("Preset %s %s (%s) v%d %s · scope %s · %s · %d products",
		p.PresetId, p.PresetKey, p.PresetType, p.VersionNo, p.VersionStatus, state.ScopeText(*p), deployable,
		len(p.Definition.Products)), PresetInfo{Preset: p}, nil
}

// --- emma_instances_list

type instancesListInput struct {
	Products []string `json:"products,omitempty" jsonschema:"keep instances of these product keys, for example virtual-machine (at most 20)"`
	Statuses []string `json:"statuses,omitempty" jsonschema:"keep instances in these statuses (default: every status but TERMINATED)"`
	Tags     []string `json:"tags,omitempty" jsonschema:"keep instances carrying these tags, each KEY:VALUE or KEY; distinct keys AND, values of one key OR"`
	Limit    int      `json:"limit,omitempty" jsonschema:"instances per page, 1–100 (default 20)"`
	Cursor   string   `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// InstanceList is a page of product instances.
type InstanceList struct {
	Items      []emma.Instance `json:"items" jsonschema:"the product instances, grouped by product: status is the inventory record's, a machine's power state is its status attribute"`
	NextCursor string          `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func (t tools) instancesList() entry {
	in := listInputSchema[instancesListInput]()
	enumItems(in, "statuses", instanceStatuses)
	in.Properties["products"].MaxItems = new(20)
	in.Properties["statuses"].MaxItems = new(20)
	return typed(&mcp.Tool{
		Name:  "emma_instances_list",
		Title: "List product instances",
		Description: "List the product instances of this project (networks, virtual machines, volumes, …), a page at a time, " +
			"optionally of some products, in some statuses or carrying some tags. Terminated instances only with statuses TERMINATED. " +
			"Read one, and what can be done to it now, with emma_instance_get.",
		InputSchema: in,
		Annotations: readAnnotations(),
	}, t.handleInstancesList)
}

func (t tools) handleInstancesList(ctx context.Context, _ *mcp.CallToolRequest, in instancesListInput) (*mcp.CallToolResult, InstanceList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), InstanceList{}, nil
	}
	f := emma.InstanceFilter{ProductKeys: in.Products}
	for _, s := range in.Statuses {
		f.Statuses = append(f.Statuses, emma.InstanceStatus(s))
	}
	for _, tag := range in.Tags {
		key, _, _ := strings.Cut(tag, ":")
		if strings.TrimSpace(key) == "" {
			return toolerr.Result(errclass.Usagef("tag %q: want KEY:VALUE or KEY", tag)), InstanceList{}, nil
		}
		f.Tags = append(f.Tags, tag)
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), InstanceList{}, nil
	}
	pg, err := c.Instances().List(ctx, f, pr)
	if err != nil {
		return toolerr.Result(err), InstanceList{}, nil
	}
	out := InstanceList{Items: []emma.Instance{}, NextCursor: nextCursor(pr, pg.Last, pg.TotalPages)}
	for _, g := range pg.Content {
		out.Items = append(out.Items, g.Instances...)
	}
	ns := make([]string, 0, len(out.Items))
	for i := range out.Items {
		ns = append(ns, instanceText(&out.Items[i]))
	}
	return pageLine(len(ns), int64(pg.TotalElements), "instances", ns, out.NextCursor), out, nil
}

// instanceText is "virtual-machine web (ACTIVE, POWERED_ON)".
func instanceText(in *emma.Instance) string {
	s := in.ProductKey
	if n := state.Name(in); n != "" {
		s += " " + n
	}
	s += " (" + string(in.Status)
	if m, ok := state.MachineState(in); ok {
		s += ", " + m
	}
	return s + ")"
}

// --- emma_instance_get

type instanceGetInput struct {
	InstanceID string `json:"instanceId" jsonschema:"the product instance's id (productInstanceId of emma_instances_list)"`
}

// InstanceInfo is a product instance and what can be done to it now.
type InstanceInfo struct {
	Instance   *emma.Instance           `json:"instance" jsonschema:"the instance: product, record status, attributes (a machine's power state is its status attribute), parent links, the order that made it, price"`
	Operations *emma.InstanceOperations `json:"operations" jsonschema:"the operations it offers (PAUSE, RESUME, REBOOT, DELETE, …), each with isEligible now and, if not, ineligibilityReason and requiredProductState"`
}

func (t tools) instanceGet() entry {
	return typed(&mcp.Tool{
		Name:  "emma_instance_get",
		Title: "Get a product instance",
		Description: "Show a product instance (product, name, record status, a machine's state, provider, price, attributes, links) " +
			"and the operations it offers now, each eligible or not and why: UNSETTLED_STATUS (an order holds it: wait), " +
			"WRONG_PRODUCT_STATE (it needs another state, named), STATE_UNKNOWN, AVAILABILITY_CONDITION_UNMET.",
		Annotations: readAnnotations(),
	}, t.handleInstanceGet)
}

func (t tools) handleInstanceGet(ctx context.Context, _ *mcp.CallToolRequest, in instanceGetInput) (*mcp.CallToolResult, InstanceInfo, error) {
	id, err := state.ParseID("instanceId", in.InstanceID)
	if err != nil {
		return toolerr.Result(err), InstanceInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), InstanceInfo{}, nil
	}
	inst, err := c.Instances().Get(ctx, id)
	if err != nil {
		return toolerr.Result(err), InstanceInfo{}, nil
	}
	ops, err := c.Instances().Operations(ctx, id)
	if err != nil {
		return toolerr.Result(err), InstanceInfo{}, nil
	}
	if ops.Operations == nil {
		ops.Operations = []emma.InstanceOperation{}
	}
	now, _ := state.Eligible(ops)
	eligible := "none"
	if len(now) > 0 {
		eligible = strings.Join(now, ", ")
	}
	provider := ""
	if inst.ProviderCode != nil && *inst.ProviderCode != "" {
		provider = " · " + *inst.ProviderCode
	}
	return textResult("Instance %s %s%s · eligible now: %s", inst.ProductInstanceId, instanceText(inst), provider, eligible),
		InstanceInfo{Instance: inst, Operations: ops}, nil
}

// --- emma_orders_list

type ordersListInput struct {
	Stages  []string `json:"stages,omitempty" jsonschema:"keep orders in these stages"`
	Sources []string `json:"sources,omitempty" jsonschema:"keep orders from these sources"`
	PlanID  string   `json:"planId,omitempty" jsonschema:"keep the orders placed from this plan id"`
	Query   string   `json:"query,omitempty" jsonschema:"free text matched against the order's name"`
	Limit   int      `json:"limit,omitempty" jsonschema:"orders per page, 1–100 (default 20)"`
	Cursor  string   `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page; limit is then the previous page's"`
}

// OrderList is a page of orders, newest first.
type OrderList struct {
	Items      []emma.OrderSummary `json:"items" jsonschema:"the orders, newest first: status, stage (DEPLOYING, DONE, ATTENTION), type, source"`
	NextCursor string              `json:"nextCursor,omitempty" jsonschema:"the cursor of the next page; absent on the last page"`
}

func (t tools) ordersList() entry {
	in := listInputSchema[ordersListInput]()
	enumItems(in, "stages", orderStages)
	enumItems(in, "sources", orderSources)
	return typed(&mcp.Tool{
		Name:  "emma_orders_list",
		Title: "List orders",
		Description: "List the orders of this project, newest first, a page at a time: what carried out a plan or a day-2 operation. " +
			"Filter by stage (ATTENTION: failed or needs a look), source, the plan it came from, or text in its name. " +
			"Read one with emma_order_get; follow a running one with emma_order_wait.",
		InputSchema: in,
		Annotations: readAnnotations(),
	}, t.handleOrdersList)
}

func (t tools) handleOrdersList(ctx context.Context, _ *mcp.CallToolRequest, in ordersListInput) (*mcp.CallToolResult, OrderList, error) {
	pr, err := pageRequest(in.Limit, in.Cursor)
	if err != nil {
		return toolerr.Result(err), OrderList{}, nil
	}
	f := emma.OrderFilter{Stages: in.Stages, Sources: in.Sources, Query: in.Query}
	if in.PlanID != "" {
		if f.DeploymentPlanID, err = state.ParseID("planId", in.PlanID); err != nil {
			return toolerr.Result(err), OrderList{}, nil
		}
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), OrderList{}, nil
	}
	pg, err := c.Orders().List(ctx, f, pr)
	if err != nil {
		return toolerr.Result(err), OrderList{}, nil
	}
	page, size, total, totalPages := state.OrderPaging(pg, pr)
	if totalPages < 0 {
		// No total: a page that fills the size asked for may have a
		// successor; a short one is the last.
		totalPages = page + 1
		if len(pg.Content) >= size {
			totalPages++
		}
	}
	out := OrderList{Items: pg.Content, NextCursor: nextCursor(emma.PageRequest{Page: page, Size: pr.Size}, nil, totalPages)}
	if out.Items == nil {
		out.Items = []emma.OrderSummary{}
	}
	ns := make([]string, 0, len(out.Items))
	for _, o := range out.Items {
		n := o.OrderId.String()
		if o.Name != nil && *o.Name != "" {
			n = *o.Name
		}
		ns = append(ns, n+" "+o.Status)
	}
	return pageLine(len(ns), total, "orders", ns, out.NextCursor), out, nil
}

// --- emma_order_get

type orderGetInput struct {
	OrderID string `json:"orderId" jsonschema:"the order's id (orderId of emma_orders_list, or of the order a write returned)"`
}

// OrderInfo is an order and what it did to each product instance.
type OrderInfo struct {
	Order   *emma.OrderProgress `json:"order" jsonschema:"the order as order fulfilment tracks it: status, stage, statusReason and failureDetails, steps, resources"`
	Changes *emma.OrderChanges  `json:"changes" jsonschema:"what it did to each product instance it touched, as product inventory's journal records it: created or not, status before and after, the changed fields"`
}

func (t tools) orderGet() entry {
	return typed(&mcp.Tool{
		Name:  "emma_order_get",
		Title: "Get an order",
		Description: "Show an order: its status (accepted, running, completed, failed, partial_failure, accept_failed), stage, " +
			"failure reason and details, steps and resources, and what it did to each product instance " +
			"(created or not, status before and after, changed fields). It does not wait: emma_order_wait does.",
		Annotations: readAnnotations(),
	}, t.handleOrderGet)
}

func (t tools) handleOrderGet(ctx context.Context, _ *mcp.CallToolRequest, in orderGetInput) (*mcp.CallToolResult, OrderInfo, error) {
	id, err := state.ParseID("orderId", in.OrderID)
	if err != nil {
		return toolerr.Result(err), OrderInfo{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), OrderInfo{}, nil
	}
	o, err := c.Orders().Get(ctx, id)
	if err != nil {
		return toolerr.Result(err), OrderInfo{}, nil
	}
	ch, err := c.Orders().Changes(ctx, id)
	if err != nil {
		return toolerr.Result(err), OrderInfo{}, nil
	}
	changed := make([]string, 0, len(ch.ProductInstances))
	for _, pi := range ch.ProductInstances {
		before := "-"
		if pi.StatusBefore != nil {
			before = string(*pi.StatusBefore)
		}
		changed = append(changed, fmt.Sprintf("%s %s→%s", pi.ProductKey, before, pi.StatusAfter))
	}
	return textResult("%s · %d instances: %s", orderText(o), len(changed), names(changed)), OrderInfo{Order: o, Changes: ch}, nil
}

// orderText is "Order ID (name) completed · DONE · create", with the reason
// of a failure.
func orderText(o *emma.OrderProgress) string {
	s := "Order " + o.OrderId.String()
	if o.Name != nil && *o.Name != "" {
		s += " (" + *o.Name + ")"
	}
	s += " " + o.Status + " · " + string(o.Stage) + " · " + o.OrderType
	if o.StatusReason != nil && *o.StatusReason != "" {
		// A reason may run over several lines; the summary is one.
		s += " · " + strings.Join(strings.Fields(*o.StatusReason), " ")
	}
	return s
}

// --- emma_order_wait

// Bounds of emma_order_wait's timeoutSeconds. A proxy in front of the remote
// server may end a request after 30 seconds, progress notifications or not,
// and the client then gets no answer: a call must return before that, and a
// longer order takes more calls.
const (
	defaultWaitSeconds = 20
	maxWaitSeconds     = 25
)

// waitTuning is how emma_order_wait polls; tests shrink it.
type waitTuning struct {
	// second is the length of one timeoutSeconds; 0: a second.
	second time.Duration
	// interval and maxInterval are the pauses between polls; 0: the SDK's.
	interval, maxInterval time.Duration
}

type orderWaitInput struct {
	OrderID        string `json:"orderId" jsonschema:"the order's id"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" jsonschema:"how long to wait in this call, 1–25 seconds (default 20)"`
}

// OrderWait is an order after a wait.
type OrderWait struct {
	Order *emma.OrderProgress `json:"order" jsonschema:"the order's last status read"`
	Done  bool                `json:"done" jsonschema:"true when it completed; false when it still runs: call emma_order_wait again (do not order again)"`
}

func (t tools) orderWait() entry {
	in, err := jsonschema.For[orderWaitInput](schemaOptions)
	if err != nil {
		panic(err)
	}
	p := in.Properties["timeoutSeconds"]
	p.Minimum, p.Maximum, p.Default = new(float64(1)), new(float64(maxWaitSeconds)), json.RawMessage(fmt.Sprint(defaultWaitSeconds))
	return typed(&mcp.Tool{
		Name:  "emma_order_wait",
		Title: "Wait for an order",
		Description: "Wait up to timeoutSeconds (default 20, at most 25) for an order to end, reporting progress while it runs, " +
			"and return its last status: done true when it completed, done false when it still runs (call again; it never orders anything). " +
			"An order that ended failed or partial_failure is an ORDER_FAILED error with details {orderId, status, statusReason}: " +
			"read emma_order_get for what happened to each instance. A finished order returns at once.",
		InputSchema: in,
		Annotations: readAnnotations(),
	}, t.handleOrderWait)
}

func (t tools) handleOrderWait(ctx context.Context, req *mcp.CallToolRequest, in orderWaitInput) (*mcp.CallToolResult, OrderWait, error) {
	id, err := state.ParseID("orderId", in.OrderID)
	if err != nil {
		return toolerr.Result(err), OrderWait{}, nil
	}
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), OrderWait{}, nil
	}
	if in.TimeoutSeconds == 0 {
		in.TimeoutSeconds = defaultWaitSeconds
	}
	second := t.wait.second
	if second <= 0 {
		second = time.Second
	}
	opts := state.WaitOptions{Timeout: time.Duration(in.TimeoutSeconds) * second,
		Interval: t.wait.interval, MaxInterval: t.wait.maxInterval}
	if token := req.Params.GetProgressToken(); token != nil {
		opts.OnPoll = progress(ctx, req.Session, token, opts.Timeout)
	}
	st, done, err := state.Wait(ctx, c, id, opts)
	if err != nil {
		return toolerr.Result(err), OrderWait{}, nil
	}
	if done {
		return textResult("%s", orderText(st)), OrderWait{Order: st, Done: true}, nil
	}
	return textResult("%s · still running after %ds: call emma_order_wait again; do not order again", orderText(st), in.TimeoutSeconds),
		OrderWait{Order: st}, nil
}

// progress returns the poll hook that reports each status read to the
// client as a progress notification of token: the seconds waited of the
// timeout, and the order's status. Progress grows with every notification,
// as the spec asks; a notification that cannot be sent is dropped.
func progress(ctx context.Context, ss *mcp.ServerSession, token any, timeout time.Duration) func(*emma.OrderProgress, time.Duration) {
	last := -1.0
	return func(st *emma.OrderProgress, waited time.Duration) {
		p := math.Round(waited.Seconds()*1000) / 1000
		if p <= last {
			p = last + 0.001
		}
		last = p
		_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token, Progress: p, Total: timeout.Seconds(),
			Message: fmt.Sprintf("order %s %s (%s)", st.OrderId, st.Status, st.Stage),
		})
	}
}
