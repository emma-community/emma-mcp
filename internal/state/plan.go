package state

// Copied from emma-cli-v3 internal/cli/plan.go (origin/main ec5c3bd):
// parseID and orderable. Adapted: a usage error names the tool argument
// (planId) rather than the CLI's positional argument, and the refusal
// points at emma_plan_get. The commands (check, create, get, list, delete,
// order) are left out: the tools call the SDK themselves.

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// ParseID parses the UUID s of the argument what, or fails with a usage
// error.
func ParseID(what, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	if err != nil {
		return uuid.Nil, errclass.Usagef("%s %q is not a UUID", what, s)
	}
	return id, nil
}

// Orderable returns the plan's projection token, or refuses a plan that
// cannot be ordered (PLAN_NOT_EXECUTABLE, details {planId, blockers}).
func Orderable(p *emma.Plan) (string, error) {
	if p.IsExecutable && p.ProjectionToken != nil {
		return *p.ProjectionToken, nil
	}
	return "", &errclass.RefusedError{
		Code:    "PLAN_NOT_EXECUTABLE",
		Msg:     fmt.Sprintf("plan %s cannot be ordered: %d blockers (see emma_plan_get)", p.PlanId, len(deref(p.Blockers))),
		Details: map[string]any{"planId": p.PlanId, "blockers": deref(p.Blockers)},
	}
}
