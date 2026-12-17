package state

// Copied from emma-cli-v3 internal/cli/instance.go at origin/main b5a4a09
// (internal/ unchanged since ec5c3bd): the order placement of act.
// Adapted: no confirmation and no --wait (the tools return the order at
// once; emma_order_wait follows it), so the state check after the order
// (checkState, settle, targetStates) is left out; the notes name the tools.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// Act places a day-2 order of action on instance id. A key of the caller's
// (uuid.Nil: none, a fresh one is sent) is the Idempotency-Key, to replay an
// order whose outcome was unknown. An instance that does not exist is
// NOT_FOUND and nothing is ordered; under a key of the caller's the earlier
// order under that key may be what deleted it, which the error says.
func Act(ctx context.Context, c *emma.Client, id uuid.UUID, action emma.Action, key uuid.UUID) (*emma.Order, error) {
	orderKey := key
	if orderKey == uuid.Nil {
		orderKey = uuid.New()
	}
	o, err := c.Instances().Do(ctx, id, action, emma.WithIdempotencyKey(orderKey))
	if errors.Is(err, emma.ErrInstanceGone) && key != uuid.Nil {
		// The earlier order under this key may be what deleted it; the
		// pre-read cannot say.
		return nil, &errclass.Annotated{Err: fmt.Errorf("product instance %s does not exist (possibly deleted by the earlier order under key %s): "+
			"nothing new was ordered; confirm it with emma_orders_list or emma_order_get: %w", id, key, err),
			Extra: map[string]any{"idempotencyKey": key.String()}}
	}
	if errors.Is(err, emma.ErrInstanceGone) {
		return nil, fmt.Errorf("product instance %s does not exist in this project (deleted already?): nothing was ordered: %w", id, err)
	}
	return o, err
}
