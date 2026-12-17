package state

// Copied from emma-cli-v3 internal/cli/order.go (origin/main ec5c3bd):
// WaitOrder, partialFailureNote and defaultAcceptGrace, which wait with the
// SDK's OrdersService.Wait (emma-go-sdk-v3 v0.2.1). Adapted for a tool
// call, which must answer within about a minute and report progress while
// it waits: the SDK's wait loop is copied here, with its
// backoff, its one retry of a 404 and its three unanswered polls in a row,
// so that every poll can be reported; the CLI's emma-cli-v3
// internal/poller/poller.go was deleted from the CLI
// as unused (81df00e) and is not at ec5c3bd. A wait that runs out of time is
// no error: it returns the last status read, not done. The accept_failed
// grace counts from the order's createdAt, since one call is shorter than
// the grace; an order without createdAt counts from its first read.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"

	"github.com/emma-community/emma-mcp/internal/errclass"
)

// DefaultAcceptGrace is how long a wait polls through accept_failed, which
// the broker retries, before it reports the order as stalled.
const DefaultAcceptGrace = 3 * time.Minute

// Defaults of [WaitOptions], as the SDK's: the first pause, growing by
// half each poll up to the cap.
const (
	defaultInterval    = 2 * time.Second
	defaultMaxInterval = 30 * time.Second
	// transientLimit is how many unanswered polls in a row (5xx or no
	// answer) a wait sits out before it returns the error.
	transientLimit = 3
)

// WaitOptions tune [Wait]. The zero value waits as the SDK does, with the
// CLI's grace, for as long as ctx allows.
type WaitOptions struct {
	// Timeout ends the wait, not done, after this long; 0: ctx alone.
	Timeout time.Duration
	// Interval is the first pause between polls; MaxInterval caps it as it
	// grows by half each poll.
	Interval, MaxInterval time.Duration
	// AcceptGrace is how long after its creation an order may read
	// accept_failed before the wait reports it stalled; 0: DefaultAcceptGrace.
	AcceptGrace time.Duration
	// Now is the clock; nil: time.Now.
	Now func() time.Time
	// OnPoll, when set, is called with every status read and the time
	// waited so far.
	OnPoll func(st *emma.OrderProgress, waited time.Duration)
}

// Wait polls order id until it ends or the wait's time is up, and returns
// its last status read and whether it ended:
//   - completed: the status, true, nil;
//   - failed or partial_failure (or accept_failed past the grace counted
//     from its creation): the status and an error, an [*emma.OrderFailedError]
//     (ORDER_FAILED, details {orderId, status, statusReason}), or a
//     [*errclass.PendingError] for the stalled one (TIMEOUT);
//   - the timeout passed while it runs: the last status, false, nil;
//   - the status could not be read (an unknown order, a refusal, more than
//     three unanswered polls in a row, ctx ended): the error.
func Wait(ctx context.Context, c *emma.Client, id uuid.UUID, o WaitOptions) (*emma.OrderProgress, bool, error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	interval, maxInterval, grace := o.Interval, o.MaxInterval, o.AcceptGrace
	if interval <= 0 {
		interval = defaultInterval
	}
	if maxInterval <= 0 {
		maxInterval = defaultMaxInterval
	}
	maxInterval = max(maxInterval, interval)
	if grace <= 0 {
		grace = DefaultAcceptGrace
	}
	parent := ctx
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}
	start := now()
	var last *emma.OrderProgress
	var firstStalled time.Time
	notFound, transient := 0, 0
	for {
		st, err := c.Orders().Get(ctx, id)
		switch {
		case err == nil:
			last, notFound, transient = st, 0, 0
			if o.OnPoll != nil {
				o.OnPoll(st, now().Sub(start))
			}
			if done, err := ended(st, now(), grace, &firstStalled); done || err != nil {
				return st, done, err
			}
		case parent.Err() != nil:
			return last, false, fmt.Errorf("waiting for order %s: %w", id, parent.Err())
		case ctx.Err() != nil:
			return timedOut(last, id, err)
		case errors.Is(err, emma.ErrOrderNotFound):
			if notFound++; notFound > 1 {
				return last, false, err
			}
		case transientErr(err):
			if transient++; transient > transientLimit {
				return last, false, err
			}
		default:
			return last, false, err
		}
		if !pause(ctx, interval) {
			if parent.Err() != nil {
				return last, false, fmt.Errorf("waiting for order %s: %w", id, parent.Err())
			}
			return timedOut(last, id, nil)
		}
		interval = min(interval+interval/2, maxInterval)
	}
}

// ended says whether st is the end of the wait: completed (true, nil), a
// failure (true, the error), accept_failed past the grace (false, the
// pending error), or still running (false, nil).
func ended(st *emma.OrderProgress, now time.Time, grace time.Duration, firstStalled *time.Time) (bool, error) {
	status := strings.ToLower(st.Status)
	switch {
	case status == "completed":
		return true, nil
	case status == "accept_failed":
		since := st.CreatedAt
		if since == nil {
			if firstStalled.IsZero() {
				*firstStalled = now
			}
			since = firstStalled
		}
		if now.Sub(*since) < grace {
			return false, nil
		}
		return false, &errclass.PendingError{
			Code: errclass.CodeAcceptStalled, Err: emma.ErrAcceptStalled,
			Msg: fmt.Sprintf("order %s is still %s %s after it was placed; it may still start, so do not order again: "+
				"check it with emma_order_get", st.OrderId, st.Status, grace),
			Details: map[string]any{"orderId": st.OrderId, "status": st.Status},
		}
	case emma.IsTerminal(status):
		return true, partialFailureNote(&emma.OrderFailedError{Order: st}, st.OrderId)
	}
	return false, nil
}

// timedOut is the end of a wait whose time is up: the last status read,
// not done; without any status read, the last error, or a timeout.
func timedOut(last *emma.OrderProgress, id uuid.UUID, err error) (*emma.OrderProgress, bool, error) {
	switch {
	case last != nil:
		return last, false, nil
	case err == nil || errors.Is(err, context.DeadlineExceeded):
		return nil, false, fmt.Errorf("order %s: no status read before the wait timed out: %w", id, context.DeadlineExceeded)
	}
	return nil, false, err
}

// transientErr reports whether a failed poll is worth another: no answer
// (a transport error), or a 5xx.
func transientErr(err error) bool {
	var apiErr *emma.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode >= http.StatusInternalServerError
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

// pause sleeps d, and reports false when ctx ends first.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// partialFailureNote says, on an order that ended partial_failure, that some
// of its products may be running and billed, so that nobody orders again. The
// code ORDER_FAILED and the details stay those of any failed order; any
// other failure is returned as it is.
func partialFailureNote(err error, id uuid.UUID) error {
	var failed *emma.OrderFailedError
	if !errors.As(err, &failed) || failed.Order == nil || !strings.EqualFold(failed.Order.Status, "PARTIAL_FAILURE") {
		return err
	}
	return &errclass.Annotated{Err: err, Note: fmt.Sprintf(
		"some products of the order may be running and billed: do not order again; check with emma_order_get %s and emma_instances_list", id)}
}
