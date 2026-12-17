// Package toolerr turns an error into the result of a failed tool call: an
// isError result whose structuredContent is {code, message, hint, details}
// and whose one text line says the same for clients that read only text.
//
// The codes are the ones the README's Tools section lists, built on the
// CLI's exit-code classes ([errclass]):
//
//	USAGE         class 1  arguments valid by schema but wrong
//	AUTH          class 6  the token cannot be issued or is refused (401/403)
//	TIMEOUT       class 4  the call ran out of time; the order may still run
//	ORDER_FAILED  class 3  the order ended failed
//	UNKNOWN       class 5  unexpected; a write that may have been placed
//	              carries details.idempotencyKey
//	refusals      class 2  the platform refused: its own code (NOT_FOUND,
//	              CONFLICT, …) or the server's (PLAN_NOT_EXECUTABLE, …)
//
// When the classifier knows a finer code than the class's (FORBIDDEN under
// AUTH, NO_USABLE_ANSWER under UNKNOWN), it is kept as details.reason; the
// HTTP status of an API answer is details.status.
package toolerr

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// Codes of a tool error that name a class rather than a platform refusal.
const (
	CodeUsage       = "USAGE"
	CodeAuth        = "AUTH"
	CodeTimeout     = "TIMEOUT"
	CodeOrderFailed = "ORDER_FAILED"
	CodeUnknown     = "UNKNOWN"
	// CodeRefused is a platform refusal that names no code of its own.
	CodeRefused = "API_REFUSAL"
)

// Codes of a platform refusal that come with their own hint.
const (
	CodeNotFound          = "NOT_FOUND"
	CodePlanNotExecutable = "PLAN_NOT_EXECUTABLE"
	CodePlanChanged       = "PLAN_CHANGED"
	CodeConflict          = "CONFLICT"
)

// Error is the structuredContent of a failed tool call.
type Error struct {
	// Code is what the agent branches on; see the package documentation.
	Code string `json:"code" jsonschema:"USAGE, AUTH, TIMEOUT, ORDER_FAILED, UNKNOWN, or the platform's refusal code (NOT_FOUND, CONFLICT, PLAN_NOT_EXECUTABLE, PLAN_CHANGED, …)"`
	// Message is the full error message.
	Message string `json:"message" jsonschema:"what went wrong"`
	// Hint says what the agent can do next.
	Hint string `json:"hint" jsonschema:"what to do next"`
	// Details are what the platform or the server knows beyond the message,
	// for example the order of ORDER_FAILED or the idempotency key of an
	// uncertain placement; absent when there is nothing more.
	Details map[string]any `json:"details,omitempty" jsonschema:"more about the failure, for example idempotencyKey, orderId, status (HTTP) or reason"`
}

// Hints by code.
var hints = map[string]string{
	CodeUsage:   "fix the argument and call again",
	CodeAuth:    "the user must fix the credentials or the app's permission level; do not retry",
	CodeTimeout: "the order was placed and may still finish: do not order again; call again, or call emma_order_wait",
	CodeOrderFailed: "the order ended failed: read emma_order_get for what happened to each instance " +
		"before ordering again",
	CodeNotFound: "the object does not exist or this project cannot see it: list the objects to find the right id",
	CodePlanNotExecutable: "the plan cannot be ordered: resolve details.blockers, " +
		"then create the plan again",
	CodePlanChanged: "the plan changed since it was read: review details.plan, " +
		"then order it with its new projectionToken",
	CodeConflict: "the object is busy or changed: read it again, then decide whether to retry",
	CodeRefused:  "the platform refused the request: change it as the message says; do not retry it unchanged",
}

// Hints of UNKNOWN, which depend on whether anything may have been written.
const (
	hintNoWrite = "the platform gave no usable answer and nothing was written: calling again is safe"
	hintMaybe   = "the write may have been placed: check emma_orders_list, " +
		"or call again with details.idempotencyKey so that it is not placed twice"
)

// Of returns the tool error of a non-nil err.
func Of(err error) Error {
	r := errclass.Describe(err)
	class := errclass.Of(err)
	e := Error{Message: r.Error}
	switch class {
	case errclass.Usage:
		e.Code = CodeUsage
	case errclass.Auth:
		e.Code = CodeAuth
	case errclass.Timeout:
		e.Code = CodeTimeout
	case errclass.OrderFailed:
		e.Code = CodeOrderFailed
	case errclass.Unknown:
		e.Code = CodeUnknown
	default: // errclass.APIRefusal
		e.Code = r.Code
		if e.Code == "" {
			e.Code = CodeRefused
		}
	}
	e.Hint = hints[e.Code]
	switch {
	case class == errclass.Unknown && errclass.NoWrite(err):
		e.Hint = hintNoWrite
	case class == errclass.Unknown:
		e.Hint = hintMaybe
	case e.Hint == "":
		e.Hint = hints[CodeRefused]
	}
	var h *hinted
	if errors.As(err, &h) {
		e.Hint = h.hint
	}
	e.Details = details(r.Details)
	if r.Code != "" && r.Code != e.Code {
		e.Details = set(e.Details, "reason", r.Code)
	}
	if r.Status != nil {
		e.Details = set(e.Details, "status", *r.Status)
	}
	return e
}

// WithHint returns err with hint as the hint of its tool error, in place of
// the hint of its code: for example a NOT_FOUND project, whose next step is
// emma_projects_list rather than listing objects. The code and details stay
// those of err.
func WithHint(err error, hint string) error { return &hinted{err: err, hint: hint} }

// hinted is an error with a hint of its own.
type hinted struct {
	err  error
	hint string
}

func (h *hinted) Error() string { return h.err.Error() }
func (h *hinted) Unwrap() error { return h.err }

// Result returns the isError result of a non-nil err, for a tool handler to
// return in place of its output.
func Result(err error) *mcp.CallToolResult {
	e := Of(err)
	return &mcp.CallToolResult{
		IsError:           true,
		StructuredContent: e,
		Content:           []mcp.Content{&mcp.TextContent{Text: e.Code + ": " + e.Message + " (" + e.Hint + ")"}},
	}
}

// OutputSchema returns the outputSchema of a tool whose result is out: an
// object that is either out or an [Error]. Clients may validate the
// structuredContent of an error result against the tool's outputSchema too
// (the TypeScript SDK does, and with it the MCP Inspector), so the error
// must be one of the shapes the schema allows.
func OutputSchema(out *jsonschema.Schema) (*jsonschema.Schema, error) {
	if out.Type != "object" {
		return nil, fmt.Errorf("output schema of type %q, want object", out.Type)
	}
	errSchema, err := jsonschema.For[Error](nil)
	if err != nil {
		return nil, err
	}
	errSchema.Description = "a failed call (isError): follow the hint"
	return &jsonschema.Schema{Type: "object", AnyOf: []*jsonschema.Schema{out, errSchema}}, nil
}

// details returns d as a JSON object: the API's details, a map the server
// built, or nil. Details that are not an object are kept under "value".
func details(d any) map[string]any {
	switch v := d.(type) {
	case nil:
		return nil
	case map[string]any:
		return v
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(v, &m) == nil {
			return m
		}
		var other any
		if json.Unmarshal(v, &other) == nil {
			return map[string]any{"value": other}
		}
		return map[string]any{"value": string(v)}
	default:
		return map[string]any{"value": v}
	}
}

// set sets key in m (made when nil) unless m has it.
func set(m map[string]any, key string, v any) map[string]any {
	if m == nil {
		m = map[string]any{}
	}
	if _, ok := m[key]; !ok {
		m[key] = v
	}
	return m
}
