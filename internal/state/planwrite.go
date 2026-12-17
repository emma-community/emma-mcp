package state

// Copied from emma-cli-v3 at origin/main b5a4a09 (internal/ unchanged since
// ec5c3bd): planCreateFailed from internal/cli/plan.go; placeOrder,
// replayable and deleteOutcome from internal/cli/order.go. Adapted: a tool
// cannot ask again, so PlaceOrder never re-confirms a changed plan: it
// returns PLAN_CHANGED with the plan as it is now, as the CLI does under
// --yes; the notes name the tools instead of the CLI's commands.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// CodePlanChanged is the refusal of an order whose plan changed since its
// projection token was read.
const CodePlanChanged = "PLAN_CHANGED"

// PlanCreateFailed adds to a plan create whose outcome is unknown how to
// recover: a draft plan holds no resources and costs nothing, so the plan
// is looked up and a duplicate deleted; creating it again is safe.
func PlanCreateFailed(err error) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &errclass.Annotated{Err: err,
		Note: "the plan may have been saved: look for it with emma_plans_list and delete a duplicate with emma_plan_delete " +
			"(a draft costs nothing, so creating it again is safe)"}
}

// PlanChanged is the refusal of an order of plan id whose projection token
// is no longer the plan's: details {planId, plan}, the plan as it is now.
func PlanChanged(id uuid.UUID, fresh *emma.Plan, cause error) error {
	msg := fmt.Sprintf("plan %s changed since its projectionToken was read: nothing was ordered; "+
		"review details.plan and order it with its projectionToken", id)
	if cause != nil {
		msg += ": " + cause.Error()
	}
	return &errclass.RefusedError{Code: CodePlanChanged, Msg: msg,
		Details: map[string]any{"planId": id, "plan": fresh}}
}

// PlaceOrder orders plan id with token under key (uuid.Nil: a fresh key).
// A plan that changed since the token was read is refused as
// [PlanChanged], with the plan the broker sent, else as read now; it is
// never ordered with the new token, which nobody confirmed. Under a key of
// the caller's a changed plan is a different request, so the refusal says
// to order again with a new key. An order whose outcome is unknown carries
// the key, the plan id and the token: what a replay needs.
func PlaceOrder(ctx context.Context, c *emma.Client, id uuid.UUID, token string, key uuid.UUID) (*emma.Order, error) {
	orderKey := key
	if orderKey == uuid.Nil {
		orderKey = uuid.New()
	}
	o, err := c.Orders().Create(ctx, id, token, emma.WithIdempotencyKey(orderKey))
	var changed *emma.PlanChangedError
	if !errors.As(err, &changed) {
		return o, replayable(err, id, token)
	}
	fresh := changed.Plan
	if fresh == nil {
		var gerr error
		if fresh, gerr = c.Plans().Get(ctx, id); gerr != nil {
			return nil, errors.Join(err, gerr)
		}
	}
	if key != uuid.Nil {
		err = fmt.Errorf("%w (order it again under a new idempotencyKey, or none)", err)
	}
	return nil, PlanChanged(id, fresh, err)
}

// replayable adds to a placement error the plan id and projection token,
// which, with the key it carries, replay the order. Other errors are
// returned as they are.
func replayable(err error, planID uuid.UUID, token string) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &errclass.Annotated{Err: err,
		Extra: map[string]any{"planId": planID, "projectionToken": token},
		Note: fmt.Sprintf("do not order again with a new key: check emma_orders_list (planId %s), or call emma_plan_order again "+
			"with idempotencyKey %s and the same projectionToken", planID, placement.IdempotencyKey)}
}

// DeleteOutcome marks the failure of a delete (plan, preset) that may have
// been processed: a 5xx, a timeout, an unreadable answer. The delete is a
// write, so the report is OUTCOME_UNKNOWN with the id, not "nothing was
// written". Other errors, and 429 (refused before it ran), are returned as
// they are.
func DeleteOutcome(err error, kind string, id uuid.UUID) error {
	var apiErr *emma.APIError
	if errclass.Of(err) != errclass.Unknown || (errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests) {
		return err
	}
	return &errclass.Annotated{Err: err, Placed: true, Code: errclass.CodeOutcomeUnknown,
		Extra: map[string]any{kind + "Id": id},
		Note: fmt.Sprintf("the delete may have been processed: check with emma_%s_get (NOT_FOUND means it is gone); "+
			"calling emma_%s_delete again is harmless (NOT_FOUND when it is done)", kind, kind)}
}
