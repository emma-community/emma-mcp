package toolerr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

func apiErr(status int, code, path string) *emma.APIError {
	return &emma.APIError{StatusCode: status, Code: code, Message: "m", Method: "GET", Path: path}
}

// TestOf_Codes: every class of the CLI maps to its code of TOOLS.md.
func TestOf_Codes(t *testing.T) {
	key := uuid.New()
	orderID := uuid.New()
	reason := "WAIT_TIMEOUT"
	tests := []struct {
		name, code, hint string
		err              error
		reason           any
	}{
		{"usage", CodeUsage, "fix the argument", errclass.Usagef("bad tag %q", "x"), nil},
		{"auth 403", CodeAuth, "do not retry", apiErr(403, "FORBIDDEN", "/v2/products"), "FORBIDDEN"},
		{"auth local", CodeAuth, "do not retry", &errclass.AuthError{Err: errors.New("no credentials")}, nil},
		{"timeout", CodeTimeout, "emma_order_wait", fmt.Errorf("waiting: %w", context.DeadlineExceeded), nil},
		{"accept stalled", CodeTimeout, "do not order again",
			&errclass.PendingError{Code: errclass.CodeAcceptStalled, Msg: "stalled", Err: emma.ErrAcceptStalled}, errclass.CodeAcceptStalled},
		{"order failed", CodeOrderFailed, "emma_order_get",
			&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: orderID, Status: "failed", StatusReason: &reason}}, nil},
		{"state", CodeOrderFailed, "emma_order_get",
			&errclass.StateError{Code: "INSTANCE_NOT_IN_TARGET_STATE", Msg: "still running"}, "INSTANCE_NOT_IN_TARGET_STATE"},
		{"unknown placement", CodeUnknown, "idempotencyKey",
			&emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key, Err: context.DeadlineExceeded}, errclass.CodeOutcomeUnknown},
		{"no answer", CodeUnknown, "calling again is safe", apiErr(502, "UNKNOWN", "/v2/products"), errclass.CodeNoUsableAnswer},
		{"not found", CodeNotFound, "list the objects", apiErr(404, "NOT_FOUND", "/v2/plans/x"), nil},
		{"conflict", CodeConflict, "read it again", apiErr(409, "CONFLICT", "/v2/orders"), nil},
		{"plan not executable", CodePlanNotExecutable, "blockers",
			&errclass.RefusedError{Code: CodePlanNotExecutable, Msg: "blocked", Details: map[string]any{"planId": "p"}}, nil},
		{"plan changed", CodePlanChanged, "projectionToken", &errclass.RefusedError{Code: CodePlanChanged, Msg: "changed"}, nil},
		{"other refusal", "ERR_LIMIT", "do not retry it unchanged", apiErr(422, "ERR_LIMIT", "/v2/plans"), nil},
		{"refusal without a code", CodeRefused, "do not retry it unchanged", apiErr(400, "", "/v2/plans"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := Of(tt.err)
			if e.Code != tt.code || !strings.Contains(e.Hint, tt.hint) || e.Message != tt.err.Error() {
				t.Errorf("got %+v, want code %s and a hint with %q", e, tt.code, tt.hint)
			}
			if got := e.Details["reason"]; got != tt.reason {
				t.Errorf("reason %v, want %v", got, tt.reason)
			}
		})
	}
}

func TestOf_Details(t *testing.T) {
	key := uuid.New()
	e := Of(&emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key, Err: apiErr(503, "UNAVAILABLE", "/v2/orders")})
	if e.Details["idempotencyKey"] != key.String() || e.Details["status"] != 503 {
		t.Errorf("placement details %v", e.Details)
	}

	orderID := uuid.New()
	e = Of(&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: orderID, Status: "failed"}})
	if e.Details["orderId"] != orderID || e.Details["status"] != "failed" {
		t.Errorf("order details %v", e.Details)
	}

	// The API's own details are kept; status and reason never overwrite them.
	api := apiErr(422, "ERR_X", "/v2/plans")
	api.Details = json.RawMessage(`{"reason":"API_REASON","field":"name"}`)
	e = Of(api)
	if e.Details["field"] != "name" || e.Details["reason"] != "API_REASON" || e.Details["status"] != 422 {
		t.Errorf("api details %v", e.Details)
	}

	if e := Of(errclass.Usagef("x")); e.Details != nil {
		t.Errorf("usage details %v", e.Details)
	}
}

func TestDetails_Shapes(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, `null`},
		{"map", map[string]any{"a": 1}, `{"a":1}`},
		{"raw object", json.RawMessage(`{"a":1}`), `{"a":1}`},
		{"raw array", json.RawMessage(`[1,2]`), `{"value":[1,2]}`},
		{"raw invalid", json.RawMessage(`{nope`), `{"value":"{nope"}`},
		{"struct", struct {
			A int `json:"a"`
		}{1}, `{"value":{"a":1}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(details(tt.in))
			if err != nil || string(b) != tt.want {
				t.Errorf("got %s %v, want %s", b, err, tt.want)
			}
		})
	}
}

func TestResult(t *testing.T) {
	res := Result(apiErr(401, "UNAUTHORIZED", "/external/v1/issue-token"))
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("result %+v", res)
	}
	e, ok := res.StructuredContent.(Error)
	if !ok || e.Code != CodeAuth {
		t.Fatalf("structuredContent %#v", res.StructuredContent)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.HasPrefix(tc.Text, "AUTH: ") || !strings.Contains(tc.Text, e.Hint) || strings.Contains(tc.Text, "\n") {
		t.Errorf("text %#v", res.Content[0])
	}
	b, _ := json.Marshal(res.StructuredContent)
	for _, k := range []string{`"code"`, `"message"`, `"hint"`, `"details"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("structuredContent %s lacks %s", b, k)
		}
	}
}

func TestOutputSchema(t *testing.T) {
	out := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"id": {Type: "string"}}, Required: []string{"id"}}
	s, err := OutputSchema(out)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var asError map[string]any
	b, _ := json.Marshal(Of(errclass.Usagef("x")))
	_ = json.Unmarshal(b, &asError)
	for _, v := range []map[string]any{{"id": "a"}, asError} {
		if err := rs.Validate(v); err != nil {
			t.Errorf("%v: %v", v, err)
		}
	}
	if err := rs.Validate(map[string]any{"other": 1}); err == nil {
		t.Error("neither shape validated")
	}
	if _, err := OutputSchema(&jsonschema.Schema{Type: "array"}); err == nil {
		t.Error("an array output was accepted")
	}
}
