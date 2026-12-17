// Package errclass sorts errors into the classes of the emma CLI's exit
// codes, which the tools report as error codes (see internal/toolerr).
//
// Copied from emma-cli-v3 internal/exitcode (origin/main ec5c3bd) and kept
// close to it, so that the two can be compared line by line. Adapted: a tool
// call has no process signals, so the CLI's interrupt phases (exit 130/143)
// are gone; a cancelled call is a call that got no answer (class 5).
//
//	0  OK            the call succeeded; an order completed
//	1  Usage         arguments valid by schema but wrong, invalid input, or a
//	                 local failure (config file)
//	2  APIRefusal    the API refused the request with a 4xx (not 401/403)
//	3  OrderFailed   an order ended failed, partial_failure or accept_failed,
//	                 or it completed but its instance is not in the state it
//	                 aimed at
//	4  Timeout       the wait ended while the order (or resource) was still
//	                 running, or the order stayed accept_failed past the
//	                 grace period; the order was placed and may still finish:
//	                 do not order again
//	5  Unknown       a write may or may not have been placed (OUTCOME_UNKNOWN,
//	                 details.idempotencyKey), or the API gave no usable answer
//	                 and nothing was written (NO_USABLE_ANSWER: 5xx, network,
//	                 408/425/429, an unreadable answer, a cancelled call)
//	6  Auth          no or wrong credentials, or the app lacks the permission
//	                 (HTTP 401 or 403, token issue refused, unreadable token)
//
// When one error matches several rows, the first match in this order wins:
// 5 (placement outcome), 3, 4, 6, 2, 5 (no usable answer), 1.
package errclass

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// Classes of an error, numbered as the emma CLI's exit codes; see the package
// documentation.
const (
	OK          = 0
	Usage       = 1
	APIRefusal  = 2
	OrderFailed = 3
	Timeout     = 4
	Unknown     = 5
	Auth        = 6
)

// UsageError is a mistake in how the command was called: a missing or invalid
// flag, a bad argument, or a prompt refused because there is no terminal.
type UsageError struct{ Msg string }

// Error returns the message.
func (e *UsageError) Error() string { return e.Msg }

// Usagef returns a [*UsageError] with a formatted message.
func Usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// RefusedError is the server refusing to go on because of what the API
// answered, without the API itself refusing a request: for example a plan
// that was saved but cannot be ordered. It exits [APIRefusal] like a 4xx;
// Code names the reason (for example "PLAN_NOT_EXECUTABLE") and Details
// says why.
type RefusedError struct {
	Code    string
	Msg     string
	Details any
}

// Error returns the message.
func (e *RefusedError) Error() string { return e.Msg }

// StateError is an order that completed while the product instance it acted
// on is not in the state the order aimed at, for example a pause that
// completed on a machine that still runs. It exits [OrderFailed]; Code
// names the reason (for example "INSTANCE_NOT_IN_TARGET_STATE") and Details
// carry both states.
type StateError struct {
	Code    string
	Msg     string
	Details any
}

// Error returns the message.
func (e *StateError) Error() string { return e.Msg }

// PendingError is an order that was placed and has not ended, for a reason
// other than the user's --timeout: for example one stuck in accept_failed
// past the grace period. It exits [Timeout]; the order may still start, so
// the message says not to order again. Err, when set, is the cause.
type PendingError struct {
	Code    string
	Msg     string
	Details any
	Err     error
}

// Error returns the message.
func (e *PendingError) Error() string { return e.Msg }

// Unwrap returns the cause.
func (e *PendingError) Unwrap() error { return e.Err }

// AuthError is a local authentication failure, such as no credentials at all.
type AuthError struct{ Err error }

// Error returns the cause's message.
func (e *AuthError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *AuthError) Unwrap() error { return e.Err }

// Annotated adds details to the report of Err without changing its exit
// code: for example the plan id and projection token of an apply whose
// outcome is unknown, so that the order can be replayed. Note, when set, is
// appended to the message. Placed marks that an order exists, so that the
// error is not presented as "nothing was written".
type Annotated struct {
	Err    error
	Extra  map[string]any
	Note   string
	Placed bool
	// Code, when set, replaces the code of the report (for example
	// OUTCOME_UNKNOWN over the HTTP status's code).
	Code string
}

// Error returns the message of Err, then Note.
func (e *Annotated) Error() string {
	if e.Note == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Note
}

// Unwrap returns the cause.
func (e *Annotated) Unwrap() error { return e.Err }

// NoAnswerError is a request that got no usable answer and wrote nothing: the
// message says that retrying is safe.
type NoAnswerError struct{ Err error }

// Error returns the cause's message and that retrying is safe.
func (e *NoAnswerError) Error() string {
	return e.Err.Error() + " (the API gave no usable answer; nothing was written, so retrying is safe)"
}

// Unwrap returns the cause.
func (e *NoAnswerError) Unwrap() error { return e.Err }

// Of returns the exit code for err: [OK] for nil.
func Of(err error) int {
	if err == nil {
		return OK
	}
	var placement *emma.PlacementError
	switch {
	case errors.As(err, &placement),
		errors.Is(err, emma.ErrOutcomeUnknown),
		errors.Is(err, emma.ErrPossiblyPlaced),
		errors.Is(err, emma.ErrReplayConflict):
		return Unknown
	}
	switch {
	case errors.Is(err, emma.ErrAcceptStalled), errors.As(err, new(*PendingError)):
		return Timeout
	case errors.Is(err, emma.ErrOrderFailed), errors.As(err, new(*StateError)):
		return OrderFailed
	case errors.Is(err, context.DeadlineExceeded):
		// A deadline of the HTTP client (a token or API read) is no answer, not a wait.
		if noAnswer(err) {
			return Unknown
		}
		return Timeout
	}
	var decode *emma.DecodeError
	if errors.As(err, &decode) {
		if decode.Source == "token" {
			return Auth
		}
		return Unknown
	}
	if isAuth(err) {
		return Auth
	}
	var refused *RefusedError
	if errors.As(err, &refused) {
		return APIRefusal
	}
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) {
		if retryable(apiErr.StatusCode) || apiErr.StatusCode < 400 || apiErr.StatusCode >= 500 {
			return Unknown
		}
		return APIRefusal
	}
	// A call the client cancelled got no answer; a cancelled write is a
	// placement error above.
	if noAnswer(err) || errors.Is(err, context.Canceled) {
		return Unknown
	}
	return Usage
}

// retryable reports whether an HTTP status says "try again later" rather than
// "this request is wrong".
func retryable(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests
}

func isAuth(err error) bool {
	var authErr *AuthError
	if errors.As(err, &authErr) ||
		errors.Is(err, emma.ErrNoCredentials) ||
		errors.Is(err, emma.ErrTokenClaims) ||
		errors.Is(err, emma.ErrProjectNotListed) {
		return true
	}
	var apiErr *emma.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return true
	}
	// The token endpoints refuse bad credentials with a 4xx of their own;
	// "try again later" answers are no verdict on the credentials.
	return apiErr.StatusCode < 500 && !retryable(apiErr.StatusCode) &&
		(strings.HasSuffix(apiErr.Path, "/v1/issue-token") || strings.HasSuffix(apiErr.Path, "/v1/refresh-token"))
}

// noAnswer reports whether err is a request that got no HTTP answer. It
// matches the HTTP client's *url.Error and *net.OpError, not net.Error: a
// syscall.Errno satisfies that interface, so a local file error would match.
func noAnswer(err error) bool {
	var urlErr *url.Error
	var opErr *net.OpError
	return errors.As(err, &urlErr) || errors.As(err, &opErr)
}

// NoWrite reports whether err is an exit-5 error of a request that wrote
// nothing: a read, or a write refused before it was processed. A placement
// error, or an error that carries a placed order, is not.
func NoWrite(err error) bool {
	if Of(err) != Unknown {
		return false
	}
	var placement *emma.PlacementError
	var ann *Annotated
	if errors.As(err, &placement) || errors.Is(err, emma.ErrOutcomeUnknown) || errors.Is(err, emma.ErrPossiblyPlaced) ||
		errors.Is(err, emma.ErrReplayConflict) {
		return false
	}
	return !errors.As(err, &ann) || !ann.Placed
}

// Report is the machine-readable form of an error, {error, status, code,
// details}; internal/toolerr turns it into a tool error.
type Report struct {
	// Error is the full error message.
	Error string `json:"error"`
	// Status is the HTTP status of the API answer, or null when there was none.
	Status *int `json:"status"`
	// Code is the API envelope's code (for example "FORBIDDEN") when the API
	// answered, else the CLI's name for the exit code (for example "USAGE").
	Code string `json:"code"`
	// Details is the API envelope's details verbatim, or what the CLI knows
	// about an order outcome; null when there is nothing more.
	Details any `json:"details"`
}

// names are the Code of a [Report] without an API answer, by exit code.
var names = map[int]string{
	Usage:       "USAGE",
	APIRefusal:  "API_REFUSAL",
	OrderFailed: "ORDER_FAILED",
	Timeout:     "TIMEOUT",
	OK:          "OK",
	Unknown:     CodeOutcomeUnknown,
	Auth:        "AUTH",
}

// Codes of a [Report] that are not the name of an exit code.
const (
	// CodeOutcomeUnknown is exit 5 of a write that may have been processed.
	CodeOutcomeUnknown = "OUTCOME_UNKNOWN"
	// CodeNoUsableAnswer is exit 5 without a write: the API gave no usable
	// answer, nothing was ordered, and retrying is safe.
	CodeNoUsableAnswer = "NO_USABLE_ANSWER"
	// CodeAcceptStalled is exit 4: the order stayed accept_failed past the
	// grace period; it may still start.
	CodeAcceptStalled = "ORDER_ACCEPT_STALLED"
)

// bodyPreviewRunes bounds the body of a non-envelope answer in a report.
const bodyPreviewRunes = 200

// Describe returns the [Report] of a non-nil err.
func Describe(err error) Report {
	code := Of(err)
	r := Report{Error: err.Error(), Code: names[code]}
	var placement *emma.PlacementError
	var failed *emma.OrderFailedError
	var apiErr *emma.APIError
	var refused *RefusedError
	var state *StateError
	var pending *PendingError
	switch {
	case errors.As(err, &refused):
		r.Code, r.Details = refused.Code, refused.Details
	case errors.As(err, &state):
		r.Code, r.Details = state.Code, state.Details
	case errors.As(err, &pending):
		r.Code, r.Details = pending.Code, pending.Details
	case errors.As(err, &placement):
		d := map[string]any{"idempotencyKey": placement.IdempotencyKey.String()}
		if placement.Outcome != nil {
			d["outcome"] = placement.Outcome.Error()
		}
		r.Details = d
	case errors.As(err, &failed) && failed.Order != nil:
		d := map[string]any{"orderId": failed.Order.OrderId, "status": failed.Order.Status}
		if failed.Order.StatusReason != nil {
			d["statusReason"] = *failed.Order.StatusReason
		}
		r.Details = d
	}
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		r.Status, r.Code = &status, apiErr.Code
		if r.Details == nil && len(apiErr.Details) > 0 {
			r.Details = apiErr.Details
		}
		extra := map[string]any{}
		if apiErr.RetryAfter > 0 {
			extra["retryAfterSeconds"] = int(apiErr.RetryAfter.Seconds())
		}
		if apiErr.Code == "UNKNOWN" && apiErr.BodyPreview != "" {
			extra["bodyPreview"] = truncateRunes(apiErr.BodyPreview, bodyPreviewRunes)
		}
		addDetails(&r, extra)
	}
	if code == Unknown && (r.Code == "" || r.Code == "UNKNOWN" || r.Code == names[Unknown]) {
		r.Code = names[Unknown]
		if NoWrite(err) {
			r.Code = CodeNoUsableAnswer
		}
	}
	var ann *Annotated
	for e := err; e != nil; {
		if !errors.As(e, &ann) {
			break
		}
		addDetails(&r, ann.Extra)
		if ann.Code != "" {
			r.Code = ann.Code
		}
		e = ann.Err
	}
	return r
}

// addDetails merges extra into the details of r: details that are a JSON
// object (the API's) or absent take the keys; any other details are kept as
// they are.
func addDetails(r *Report, extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	switch d := r.Details.(type) {
	case nil:
		r.Details = copyMap(nil, extra)
	case map[string]any:
		copyMap(d, extra)
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(d, &m) == nil && m != nil {
			r.Details = copyMap(m, extra)
		}
	}
}

// copyMap sets the keys of src in dst (made when nil) unless dst has them.
func copyMap(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for k, v := range src {
		if _, ok := dst[k]; !ok {
			dst[k] = v
		}
	}
	return dst
}

// truncateRunes returns the first n runes of s.
func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
