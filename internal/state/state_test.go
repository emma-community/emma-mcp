package state

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/config"
	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/testutil"
)

// from decodes JSON into a new T.
func from[T any](t *testing.T, s string) *T {
	t.Helper()
	v := new(T)
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPlanInfo(t *testing.T) {
	p := from[emma.Plan](t, `{"planId":"`+testutil.PlanID+`","name":"web","versionNo":2,"isExecutable":true,"products":[],
		"projection":{"costDelta":{"currency":"EUR","confidence":"EXACT","proposedMonthlyAmount":7.5,"deltaMonthlyAmount":2.5},
		"limitVerdict":{"isWithinLimits":true}},
		"moneyVerdict":{"status":"NOT_EVALUATED","reason":"PRICE_UNAVAILABLE"}}`)
	info := PlanInfoOf(p)
	if got := info.Price(); got != "EUR 7.50/month (EXACT), change +2.50" {
		t.Errorf("price %q", got)
	}
	if info.Limits() != "within limits" || info.MoneyLimits() != "NOT_EVALUATED: PRICE_UNAVAILABLE" || info.Version != 2 {
		t.Errorf("verdicts %q %q", info.Limits(), info.MoneyLimits())
	}
	// The last price, when the projection has none.
	p = from[emma.Plan](t, `{"planId":"`+testutil.PlanID+`","name":"web","products":[],
		"lastPrice":{"currency":"EUR","confidence":"ESTIMATED","monthlyAmount":5.49,"pricedAt":"2026-12-01T10:00:00+01:00"}}`)
	info = PlanInfoOf(p)
	if got := info.Price(); got != "EUR 5.49/month (ESTIMATED, last priced 2026-12-01T09:00:00Z)" {
		t.Errorf("last price %q", got)
	}
	if info.Limits() != "unknown" || info.MoneyLimits() != "unknown" || info.breaches() != nil {
		t.Errorf("unknown verdicts %q %q", info.Limits(), info.MoneyLimits())
	}
	// A check without any price.
	c := from[emma.PlanCheck](t, `{"name":"web","isExecutable":false,"products":[],"blockers":[{"blockerKind":"MISSING_ATTRIBUTE","attributeKey":"cidr","message":"set it"}],
		"projection":{"limitVerdict":{"isWithinLimits":false,"breaches":[{"limitKey":"vcpu"}]}}}`)
	info = CheckInfo(c)
	if info.Price() != "unknown" || info.Limits() != "1 breached" || info.Executable || BlockerText(info.Blockers[0]) != "MISSING_ATTRIBUTE cidr: set it" {
		t.Errorf("check %+v", info)
	}
}

func TestBlockerText(t *testing.T) {
	for want, b := range map[string]string{
		"QUOTA: full":            `{"blockerKind":"QUOTA","message":"full"}`,
		"MISSING subnet: x":      `{"blockerKind":"MISSING","productKey":"subnet","message":"x"}`,
		"MISSING subnet.cidr: x": `{"blockerKind":"MISSING","productKey":"subnet","attributeKey":"cidr","message":"x"}`,
	} {
		blocker := from[emma.Plan](t, `{"planId":"`+testutil.PlanID+`","name":"p","products":[],"blockers":[`+b+`]}`)
		if got := BlockerText((*blocker.Blockers)[0]); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestOrderable(t *testing.T) {
	p := from[emma.Plan](t, `{"planId":"`+testutil.PlanID+`","name":"p","products":[],"isExecutable":true,"projectionToken":"tok"}`)
	if tok, err := Orderable(p); err != nil || tok != "tok" {
		t.Errorf("orderable: %q %v", tok, err)
	}
	p = from[emma.Plan](t, `{"planId":"`+testutil.PlanID+`","name":"p","products":[],"isExecutable":false,"blockers":[{"blockerKind":"Q","message":"m"}]}`)
	_, err := Orderable(p)
	var refused *errclass.RefusedError
	if !errors.As(err, &refused) || refused.Code != "PLAN_NOT_EXECUTABLE" || !strings.Contains(err.Error(), "1 blockers (see emma_plan_get)") ||
		errclass.Of(err) != errclass.APIRefusal {
		t.Errorf("not orderable: %v", err)
	}
	if d := refused.Details.(map[string]any); d["planId"] != p.PlanId || len(d["blockers"].([]broker.PlanBlocker)) != 1 {
		t.Errorf("details %v", refused.Details)
	}
}

func TestParseID(t *testing.T) {
	if id, err := ParseID("planId", " "+testutil.PlanID+" "); err != nil || id.String() != testutil.PlanID {
		t.Errorf("%v %v", id, err)
	}
	if _, err := ParseID("planId", "nope"); errclass.Of(err) != errclass.Usage || err.Error() != `planId "nope" is not a UUID` {
		t.Errorf("%v", err)
	}
}

func TestInstanceHelpers(t *testing.T) {
	vm := from[emma.Instance](t, `{"productInstanceId":"`+testutil.VMID+`","productKey":"virtual-machine","status":"ACTIVE",
		"attributes":[{"attributeKey":"name","value":"web"},{"attributeKey":"status","value":"POWERED_OFF"}]}`)
	if Name(vm) != "web" || InstanceState(vm) != "POWERED_OFF" {
		t.Errorf("vm %q %q", Name(vm), InstanceState(vm))
	}
	net := from[emma.Instance](t, `{"productInstanceId":"`+testutil.NetworkID+`","productKey":"network","status":"BUSY",
		"attributes":[{"attributeKey":"name","value":7},{"attributeKey":"status","value":""}]}`)
	if Name(net) != "" || InstanceState(net) != "BUSY" {
		t.Errorf("network %q %q", Name(net), InstanceState(net))
	}
	if _, ok := MachineState(from[emma.Instance](t, `{"productKey":"x","status":"ACTIVE"}`)); ok {
		t.Error("a state without attributes")
	}
	ops := from[emma.InstanceOperations](t, `{"operations":[
		{"operationType":"PAUSE","isEligible":true,"isImmediate":false,"reversibilityClass":"REVERSIBLE","attributes":[]},
		{"operationType":"RESUME","isEligible":false,"ineligibilityReason":"WRONG_PRODUCT_STATE","requiredProductState":"POWERED_OFF","isImmediate":false,"reversibilityClass":"REVERSIBLE","attributes":[]},
		{"operationType":"REBOOT","isEligible":false,"ineligibilityReason":"UNSETTLED_STATUS","isImmediate":false,"reversibilityClass":"REVERSIBLE","attributes":[]},
		{"operationType":"RESIZE","isEligible":false,"isImmediate":false,"reversibilityClass":"REVERSIBLE","attributes":[]}]}`)
	now, not := Eligible(ops)
	if strings.Join(now, ",") != "PAUSE" ||
		strings.Join(not, "; ") != "RESUME (WRONG_PRODUCT_STATE, needs POWERED_OFF); REBOOT (UNSETTLED_STATUS); RESIZE (not eligible)" {
		t.Errorf("eligible %v, not %v", now, not)
	}
}

func TestScopeText(t *testing.T) {
	if ScopeText(emma.Preset{}) != "-" || ScopeText(*from[emma.Preset](t, `{"scopeLevel":"PROJECT"}`)) != "PROJECT" {
		t.Error("scope text")
	}
}

func TestOrderPaging(t *testing.T) {
	pg := from[emma.OrderPage](t, `{"content":[{"orderId":"`+testutil.OrderID+`"}],"page":{"number":3,"size":10,"totalElements":31,"totalPages":4}}`)
	if page, size, total, pages := OrderPaging(pg, emma.PageRequest{Page: 1, Size: 5}); page != 3 || size != 10 || total != 31 || pages != 4 {
		t.Errorf("%d %d %d %d", page, size, total, pages)
	}
	pg = from[emma.OrderPage](t, `{"content":[{"orderId":"`+testutil.OrderID+`"}],"page":{}}`)
	if page, size, total, pages := OrderPaging(pg, emma.PageRequest{Page: 1, Size: 5}); page != 1 || size != 5 || total != 1 || pages != -1 {
		t.Errorf("%d %d %d %d", page, size, total, pages)
	}
}

// client is an SDK client of a fake gateway with the state routes.
func client(t *testing.T) (*emma.Client, *testutil.Gateway) {
	t.Helper()
	g := testutil.NewGateway(t)
	g.State()
	c, err := auth.NewServiceApp(config.Settings{APIURL: g.BaseURL(), ClientID: testutil.ClientID, ClientSecret: testutil.ClientSecret}, g.Client()).
		Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c, g
}

// status is an order status answer.
func status(st, createdAt string) http.HandlerFunc {
	created := ""
	if createdAt != "" {
		created = `,"createdAt":"` + createdAt + `"`
	}
	return testutil.Reply(http.StatusOK, `{"orderId":"`+testutil.OrderID+`","status":"`+st+`","stage":"DEPLOYING","orderType":"create","createdBy":{},"resources":[]`+created+`}`)
}

var fast = WaitOptions{Interval: time.Millisecond, MaxInterval: time.Millisecond}

func TestWait_AcceptFailedGrace(t *testing.T) {
	c, g := client(t)
	id := uuid.MustParse(testutil.OrderID)
	// Within the grace counted from createdAt, accept_failed is polled on.
	recent := time.Now().UTC().Format(time.RFC3339)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Sequence(status("accept_failed", recent), status("completed", recent)))
	st, done, err := Wait(t.Context(), c, id, fast)
	if err != nil || !done || st.Status != "completed" {
		t.Errorf("recovered: %v %v %v", st, done, err)
	}
	// Without createdAt, the grace counts from the first read.
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	opts := fast
	opts.AcceptGrace = time.Minute
	opts.Now = func() time.Time { clock = clock.Add(20 * time.Second); return clock }
	g.On("GET", "{scope}/orders/"+testutil.OrderID, status("accept_failed", ""))
	st, done, err = Wait(t.Context(), c, id, opts)
	var pending *errclass.PendingError
	if !errors.As(err, &pending) || done || st == nil || pending.Code != errclass.CodeAcceptStalled || errclass.Of(err) != errclass.Timeout ||
		!errors.Is(err, emma.ErrAcceptStalled) {
		t.Errorf("stalled: %v %v %v", st, done, err)
	}
	if n := len(g.Requests("GET", "{scope}/orders/"+testutil.OrderID)); n < 4 {
		t.Errorf("%d reads before the grace ran out", n)
	}
}

func TestWait_NoStatusBeforeTimeout(t *testing.T) {
	c, g := client(t)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
		status("running", "")(w, r)
	})
	opts := fast
	opts.Timeout = 20 * time.Millisecond
	st, done, err := Wait(t.Context(), c, uuid.MustParse(testutil.OrderID), opts)
	if st != nil || done || !errors.Is(err, context.DeadlineExceeded) || errclass.Of(err) != errclass.Timeout ||
		!strings.Contains(err.Error(), "no status read before the wait timed out") {
		t.Errorf("%v %v %v", st, done, err)
	}
}

func TestWait_Cancelled(t *testing.T) {
	c, g := client(t)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, status("running", ""))
	ctx, cancel := context.WithCancel(t.Context())
	opts := WaitOptions{Interval: time.Hour, OnPoll: func(*emma.OrderProgress, time.Duration) { cancel() }}
	st, done, err := Wait(ctx, c, uuid.MustParse(testutil.OrderID), opts)
	if st == nil || done || !errors.Is(err, context.Canceled) || errclass.Of(err) != errclass.Unknown {
		t.Errorf("cancelled while pausing: %v %v %v", st, done, err)
	}
	// Cancelled during a read.
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	if _, _, err := Wait(ctx, c, uuid.MustParse(testutil.OrderID), fast); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled before: %v", err)
	}
}

func TestWait_Transient(t *testing.T) {
	c, g := client(t)
	g.On("GET", "{scope}/orders/"+testutil.OrderID, testutil.Sequence(
		testutil.Reply(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE"}`), testutil.Reply(http.StatusBadGateway, `{}`),
		testutil.Reply(http.StatusNotFound, `{"code":"NOT_FOUND"}`), status("completed", "")))
	if st, done, err := Wait(t.Context(), c, uuid.MustParse(testutil.OrderID), fast); err != nil || !done || st.Status != "completed" {
		t.Errorf("%v %v %v", st, done, err)
	}
	if transientErr(errors.New("x")) || !transientErr(&emma.APIError{StatusCode: 500}) {
		t.Error("transientErr")
	}
}
