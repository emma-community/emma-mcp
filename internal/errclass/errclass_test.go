package errclass

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

func apiErr(status int, path string) *emma.APIError {
	return &emma.APIError{StatusCode: status, Code: "CODE", Message: "m", Method: "GET", Path: path}
}

func TestOf(t *testing.T) {
	reason := "WAIT_TIMEOUT"
	failed := &emma.OrderFailedError{Order: &emma.OrderProgress{Status: "failed", StatusReason: &reason}}
	placement := func(outcome error) error {
		return &emma.PlacementError{Outcome: outcome, IdempotencyKey: uuid.New(), Err: context.DeadlineExceeded}
	}
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, OK},
		{"usage", Usagef("bad %s", "flag"), Usage},
		{"plain error", errors.New("cobra: unknown flag"), Usage},
		{"api 400", apiErr(400, "/v2/products"), APIRefusal},
		{"api 404 wrapped", fmt.Errorf("%w: %w", emma.ErrPlanGone, apiErr(404, "/v2/plans/x")), APIRefusal},
		{"api 409", apiErr(409, "/v2/orders"), APIRefusal},
		{"api 422", apiErr(422, "/v2/orders"), APIRefusal},
		{"refused", fmt.Errorf("apply: %w", &RefusedError{Code: "PLAN_NOT_EXECUTABLE", Msg: "m"}), APIRefusal},
		{"state", fmt.Errorf("pause: %w", &StateError{Code: "INSTANCE_NOT_IN_TARGET_STATE", Msg: "m"}), OrderFailed},
		{"order failed", failed, OrderFailed},
		{"order failed sentinel", fmt.Errorf("x: %w", emma.ErrOrderFailed), OrderFailed},
		{"partial failure", &emma.OrderFailedError{Order: &emma.OrderProgress{Status: "PARTIAL_FAILURE"}}, OrderFailed},
		{"deadline", fmt.Errorf("emma: waiting for order: %w", context.DeadlineExceeded), Timeout},
		{"outcome unknown", placement(emma.ErrOutcomeUnknown), Unknown},
		{"possibly placed", placement(emma.ErrPossiblyPlaced), Unknown},
		{"replay conflict", placement(emma.ErrReplayConflict), Unknown},
		{"bare sentinel", emma.ErrOutcomeUnknown, Unknown},
		{"api 500", apiErr(500, "/v2/products"), Unknown},
		{"api 502", apiErr(502, "/v2/products"), Unknown},
		{"transport", &url.Error{Op: "Get", URL: "https://x", Err: errors.New("connection refused")}, Unknown},
		{"net error", &net.OpError{Op: "dial", Err: errors.New("refused")}, Unknown},
		{"local file error", &fs.PathError{Op: "open", Path: "/x", Err: syscall.EACCES}, Usage},
		{"api 401", apiErr(401, "/v2/products"), Auth},
		{"api 403", apiErr(403, "/v2/products"), Auth},
		{"issue token 400", apiErr(400, "/external/v1/issue-token"), Auth},
		{"refresh token 404", apiErr(404, "/external/v1/refresh-token"), Auth},
		{"issue token 503", apiErr(503, "/external/v1/issue-token"), Unknown},
		{"no credentials", emma.ErrNoCredentials, Auth},
		{"token claims", fmt.Errorf("%w: not a JWT", emma.ErrTokenClaims), Auth},
		{"project not listed", fmt.Errorf("%w: p", emma.ErrProjectNotListed), Auth},
		{"auth error", &AuthError{Err: errors.New("not logged in")}, Auth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Of(tt.err); got != tt.want {
				t.Errorf("Of(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestDescribe_APIError(t *testing.T) {
	e := apiErr(403, "/v2/products")
	e.Code, e.Details = "FORBIDDEN", json.RawMessage(`{"reason":"ERR_X"}`)
	r := Describe(fmt.Errorf("listing: %w", e))
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"error":"listing: emma: GET /v2/products: HTTP 403 FORBIDDEN: m","status":403,"code":"FORBIDDEN","details":{"reason":"ERR_X"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_NoAPIAnswer(t *testing.T) {
	b, _ := json.Marshal(Describe(Usagef("--output: unknown format %q", "xml")))
	want := `{"error":"--output: unknown format \"xml\"","status":null,"code":"USAGE","details":null}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if got := Describe(&AuthError{Err: errors.New("x")}).Code; got != "AUTH" {
		t.Errorf("code %q", got)
	}
	if got := Describe(context.DeadlineExceeded).Code; got != "TIMEOUT" {
		t.Errorf("code %q", got)
	}
}

func TestDescribe_Refused(t *testing.T) {
	err := fmt.Errorf("apply: %w", &RefusedError{Code: "PLAN_NOT_EXECUTABLE", Msg: "cannot be ordered", Details: map[string]any{"planId": "p"}})
	b, _ := json.Marshal(Describe(err))
	want := `{"error":"apply: cannot be ordered","status":null,"code":"PLAN_NOT_EXECUTABLE","details":{"planId":"p"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_State(t *testing.T) {
	err := fmt.Errorf("pause: %w", &StateError{Code: "INSTANCE_NOT_IN_TARGET_STATE", Msg: "still running", Details: map[string]any{"state": "POWERED_ON"}})
	b, _ := json.Marshal(Describe(err))
	want := `{"error":"pause: still running","status":null,"code":"INSTANCE_NOT_IN_TARGET_STATE","details":{"state":"POWERED_ON"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestDescribe_Placement(t *testing.T) {
	key := uuid.New()
	cause := apiErr(503, "/v2/orders")
	r := Describe(&emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key, Err: cause})
	d, ok := r.Details.(map[string]any)
	if !ok || d["idempotencyKey"] != key.String() || d["outcome"] != emma.ErrOutcomeUnknown.Error() {
		t.Errorf("details %v", r.Details)
	}
	if r.Status == nil || *r.Status != 503 {
		t.Errorf("status %v", r.Status)
	}
	r = Describe(&emma.PlacementError{IdempotencyKey: key})
	if d := r.Details.(map[string]any); d["outcome"] != nil {
		t.Errorf("outcome without sentinel: %v", d)
	}
}

func TestDescribe_OrderFailed(t *testing.T) {
	reason := "WAIT_TIMEOUT"
	id := uuid.New()
	r := Describe(&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: id, Status: "failed", StatusReason: &reason}})
	d := r.Details.(map[string]any)
	if r.Code != "ORDER_FAILED" || d["status"] != "failed" || d["statusReason"] != reason || d["orderId"] != id {
		t.Errorf("report %+v", r)
	}
	r = Describe(&emma.OrderFailedError{Order: &emma.OrderProgress{OrderId: id, Status: "PARTIAL_FAILURE"}})
	if _, ok := r.Details.(map[string]any)["statusReason"]; ok {
		t.Error("statusReason without a reason")
	}
}

// TestOf_Cancelled: a call the client cancelled got no answer and wrote
// nothing (the CLI's interrupt before a write, exit 130); a cancelled write
// is a placement error and keeps its key.
func TestOf_Cancelled(t *testing.T) {
	err := fmt.Errorf("x: %w", context.Canceled)
	if got := Of(err); got != Unknown || !NoWrite(err) {
		t.Errorf("a bare cancellation is class %d (no write %v), want %d", got, NoWrite(err), Unknown)
	}
	if r := Describe(err); r.Code != CodeNoUsableAnswer {
		t.Errorf("code %q", r.Code)
	}
	placed := &emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: uuid.New(), Err: context.Canceled}
	if Of(placed) != Unknown || NoWrite(placed) {
		t.Errorf("a cancelled placement: class %d, no write %v", Of(placed), NoWrite(placed))
	}
}

// TestOf_AcceptStalled: accept_failed past the grace is exit 4
// with its own code and the order, never exit 3.
func TestOf_AcceptStalled(t *testing.T) {
	id := uuid.New()
	err := fmt.Errorf("wait: %w", &PendingError{Code: CodeAcceptStalled, Msg: "stalled",
		Details: map[string]any{"orderId": id, "status": "accept_failed"}, Err: emma.ErrAcceptStalled})
	if got := Of(err); got != Timeout {
		t.Fatalf("Of = %d, want %d", got, Timeout)
	}
	r := Describe(err)
	d, _ := r.Details.(map[string]any)
	if r.Code != "ORDER_ACCEPT_STALLED" || d["orderId"] != id || d["status"] != "accept_failed" {
		t.Errorf("report %+v", r)
	}
	if got := Of(fmt.Errorf("x: %w", emma.ErrAcceptStalled)); got != Timeout {
		t.Errorf("the bare sentinel exits %d, want %d", got, Timeout)
	}
}

// TestOf_UndecodableReadIsNoAnswer: an answer that cannot be
// read from a read is exit 5, "retrying is safe", not a usage error.
func TestOf_UndecodableReadIsNoAnswer(t *testing.T) {
	err := fmt.Errorf("list: %w", &emma.DecodeError{Source: "api", Op: "GET /v2/products", Err: errors.New("invalid character '<'")})
	if got := Of(err); got != Unknown {
		t.Fatalf("Of = %d, want %d", got, Unknown)
	}
	if !NoWrite(err) {
		t.Error("a read wrote nothing")
	}
	if r := Describe(err); r.Code != CodeNoUsableAnswer {
		t.Errorf("code %q, want %s", r.Code, CodeNoUsableAnswer)
	}
	if msg := (&NoAnswerError{Err: err}).Error(); !strings.Contains(msg, "retrying is safe") {
		t.Errorf("message %q", msg)
	}
	html := &emma.APIError{StatusCode: 502, Code: "UNKNOWN", Message: "bad gateway", BodyPreview: "<html>502</html>"}
	if got := Of(html); got != Unknown || Describe(html).Code != CodeNoUsableAnswer {
		t.Errorf("an HTML 502 exits %d with code %q", got, Describe(html).Code)
	}
}

func TestOf_UndecodableTokenIsAuth(t *testing.T) {
	err := fmt.Errorf("login: %w", &emma.DecodeError{Source: "token", Op: "POST /v1/issue-token", Err: errors.New("eof")})
	if got := Of(err); got != Auth {
		t.Errorf("Of = %d, want %d", got, Auth)
	}
}

// TestOf_UndecodableWriteIsUnknownWithKey: a write whose answer cannot be
// read may have happened, so it keeps its key and is not "retrying is safe".
func TestOf_UndecodableWriteIsUnknownWithKey(t *testing.T) {
	key := uuid.New()
	err := &emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: key,
		Err: &emma.DecodeError{Source: "api", Op: "POST orders", Err: errors.New("eof")}}
	if Of(err) != Unknown || NoWrite(err) {
		t.Fatalf("Of = %d, NoWrite = %v", Of(err), NoWrite(err))
	}
	r := Describe(err)
	d, _ := r.Details.(map[string]any)
	if r.Code == CodeNoUsableAnswer || d["idempotencyKey"] != key.String() {
		t.Errorf("report %+v", r)
	}
}

// TestOf_PlanFileSyntaxStaysUsage [guard]: a local parse error is still the
// user's to fix, not an unreadable API answer.
func TestOf_PlanFileSyntaxStaysUsage(t *testing.T) {
	var v any
	err := json.Unmarshal([]byte("{nope"), &v)
	if got := Of(fmt.Errorf("plan file: %w", err)); got != Usage {
		t.Errorf("Of = %d, want %d", got, Usage)
	}
}

func TestOf_RetryableStatuses(t *testing.T) {
	for _, status := range []int{408, 425, 429} {
		if got := Of(apiErr(status, "/v2/orders")); got != Unknown {
			t.Errorf("api %d exits %d, want %d", status, got, Unknown)
		}
		if got := Of(apiErr(status, "/external/v1/issue-token")); got != Unknown {
			t.Errorf("issue-token %d exits %d, want %d", status, got, Unknown)
		}
	}
	if got := Of(apiErr(400, "/external/v1/issue-token")); got != Auth {
		t.Errorf("issue-token 400 exits %d, want %d", got, Auth)
	}
	if got := Of(apiErr(404, "/v2/products")); got != APIRefusal {
		t.Errorf("api 404 exits %d, want %d", got, APIRefusal)
	}
}

// TestOf_TokenDeadlineIsNoAnswer: the HTTP client's deadline on the token
// call is no answer (exit 5); a wait's own deadline stays exit 4.
func TestOf_TokenDeadlineIsNoAnswer(t *testing.T) {
	tokenErr := &url.Error{Op: "Post", URL: "https://x/v1/issue-token", Err: context.DeadlineExceeded}
	if got := Of(fmt.Errorf("emma: POST: %w", tokenErr)); got != Unknown {
		t.Errorf("token deadline exits %d, want %d", got, Unknown)
	}
	if got := Of(fmt.Errorf("waiting: %w", context.DeadlineExceeded)); got != Timeout {
		t.Errorf("wait deadline exits %d, want %d", got, Timeout)
	}
}

func TestOf_RetryAfterSeconds(t *testing.T) {
	e := apiErr(429, "/v2/orders")
	e.RetryAfter = 7 * time.Second
	d, _ := Describe(e).Details.(map[string]any)
	if d["retryAfterSeconds"] != 7 {
		t.Errorf("details %v", d)
	}
	if d, _ := Describe(apiErr(429, "/v2/orders")).Details.(map[string]any); d != nil {
		t.Errorf("no Retry-After, no key: %v", d)
	}
	// With an envelope the API's own details are kept next to it.
	e.Details = json.RawMessage(`{"reason":"R"}`)
	d, _ = Describe(e).Details.(map[string]any)
	if d["reason"] != "R" || d["retryAfterSeconds"] != 7 {
		t.Errorf("details %v", d)
	}
}

func TestDescribe_BodyPreviewBounded(t *testing.T) {
	e := &emma.APIError{StatusCode: 502, Code: "UNKNOWN", BodyPreview: strings.Repeat("é", 500)}
	d, _ := Describe(e).Details.(map[string]any)
	if p, _ := d["bodyPreview"].(string); len([]rune(p)) > 201 || len(p) == 0 {
		t.Errorf("preview has %d runes", len([]rune(p)))
	}
	env := &emma.APIError{StatusCode: 400, Code: "BAD", BodyPreview: "x"}
	if d, _ := Describe(env).Details.(map[string]any); d != nil {
		t.Errorf("an envelope answer needs no preview: %v", d)
	}
}

func TestDescribe_AnnotatedExtra(t *testing.T) {
	err := &Annotated{Err: &emma.PlacementError{Outcome: emma.ErrOutcomeUnknown, IdempotencyKey: uuid.New()},
		Extra: map[string]any{"planId": "p"}, Note: "check"}
	r := Describe(fmt.Errorf("wrap: %w", err))
	d, _ := r.Details.(map[string]any)
	if d["planId"] != "p" || d["idempotencyKey"] == nil || !strings.HasSuffix(r.Error, ": check") {
		t.Errorf("report %+v", r)
	}
	placed := &Annotated{Err: apiErr(503, "/v2/orders/x"), Placed: true}
	if NoWrite(placed) {
		t.Error("an annotated placed order is not a no-write error")
	}
	if !NoWrite(apiErr(503, "/v2/orders/x")) {
		t.Error("a bare 503 read is a no-write error")
	}
}
