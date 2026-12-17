package testutil

// The write routes of the fake gateway: a plan check, a plan create, plan
// and preset deletes, a preset create and the orders, answered with the
// fixtures emma-cli-v3 recorded on dev and scrubbed (internal/testutil and
// its testdata at origin/main b5a4a09). Copied from the CLI's testutil:
// the routes of Commerce that write, Orders and PlanChanged. Hand-written:
// Idempotent, the broker's replay of an Idempotency-Key, and Token, the
// broker's projection-token check.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Fixture ids of the write routes.
const (
	// PlanToken is PlanID's projection token (testdata/plan-created.json);
	// ChangedPlanToken the token of the plan after it changed
	// (testdata/plan-changed.json).
	PlanToken        = "fixture-token-v1"
	ChangedPlanToken = "fixture-token-v2"
	// DeleteOrderID is the order deleting NetworkID; OperateOrderID pauses,
	// resumes or reboots VMID.
	DeleteOrderID  = "00000000-0000-4000-8000-00000000012a"
	OperateOrderID = "00000000-0000-4000-8000-000000000202"
	// CreatedPresetID is the preset a preset create answers.
	CreatedPresetID = "00000000-0000-4000-8000-000000000301"
	// GoneID is an instance, plan or preset that does not exist.
	GoneID = "00000000-0000-4000-8000-0000000000ff"
)

// Writes installs, beside [Gateway.State], the write routes: a plan check;
// a plan create saving PlanID; the deletes of PlanID, BlockedPlanID,
// PresetID and CreatedPresetID; a preset create; the orders ([Orders]: an
// order of PlanID with its token, an inline day-2 order, an inline delete),
// each replayed per Idempotency-Key ([Idempotent]); and the gone instance,
// plan and preset GoneID (404).
func (g *Gateway) Writes() {
	g.On("POST", "{scope}/deployment-plan-checks", Reply(http.StatusOK, "plan-check.json"))
	g.On("POST", "{scope}/deployment-plans", Reply(http.StatusCreated, "plan-created.json"))
	g.On("DELETE", "{scope}/deployment-plans/"+PlanID, Reply(http.StatusNoContent, ""))
	g.On("DELETE", "{scope}/deployment-plans/"+BlockedPlanID, Reply(http.StatusNoContent, ""))
	g.On("DELETE", "{scope}/deployment-plans/"+GoneID, Reply(http.StatusNotFound, "plan-gone.json"))
	g.On("GET", "{scope}/deployment-plans/"+GoneID, Reply(http.StatusNotFound, "plan-gone.json"))
	g.On("POST", "/v2/presets", Reply(http.StatusCreated, "preset-created.json"))
	g.On("DELETE", "/v2/presets/"+PresetID, Reply(http.StatusNoContent, ""))
	g.On("DELETE", "/v2/presets/"+CreatedPresetID, Reply(http.StatusNoContent, ""))
	g.On("DELETE", "/v2/presets/"+GoneID, Reply(http.StatusNotFound, `{"code":"NOT_FOUND","message":"Preset not found"}`))
	g.On("GET", "{scope}/product-instances/"+GoneID, Reply(http.StatusNotFound, "instance-gone.json"))
	g.On("POST", "{scope}/orders", Idempotent(Orders(Token(PlanToken, Reply(http.StatusCreated, "order-accepted.json")),
		Reply(http.StatusCreated, "order-operate-accepted.json"), Reply(http.StatusCreated, "order-delete-accepted.json"))))
}

// Orders answers POST …/orders by the body: an order from a plan with
// fromPlan, an inline DELETE with del, any other inline order with inline.
func Orders(fromPlan, inline, del http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		switch {
		case strings.Contains(string(body), `"deploymentPlanId"`):
			fromPlan(w, r)
		case strings.Contains(string(body), `"operationType":"DELETE"`):
			del(w, r)
		default:
			inline(w, r)
		}
	}
}

// PlanChanged is the broker's 409 refusing an order whose plan changed,
// carrying the plan as it is now (a fixture name).
func PlanChanged(planFixture string) http.HandlerFunc {
	body := `{"code":"CONFLICT","message":"The plan changed since it was confirmed","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM","plan":` +
		string(Fixture(planFixture)) + `}}`
	return Reply(http.StatusConflict, body)
}

// Token answers an order from a plan with h when it names the projection
// token want, and refuses any other token as the broker does: 409
// ERR_PLAN_CHANGED_RECONFIRM with the plan as it is (plan-created.json).
func Token(want string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ExpectedProjectionToken string `json:"expectedProjectionToken"`
		}
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		_ = json.Unmarshal(raw, &body)
		if body.ExpectedProjectionToken != want {
			PlanChanged("plan-created.json")(w, r)
			return
		}
		h(w, r)
	}
}

// Idempotent answers as the order broker does per Idempotency-Key: the
// first request of a key is h's; a later one with the same body is the
// answer h gave it (no second order), with another body a 409
// ERR_IDEMPOTENCY_CONFLICT. Only answers below 500 are kept, as the broker
// keeps the orders it accepted or refused, not its failures.
func Idempotent(h http.HandlerFunc) http.HandlerFunc {
	type kept struct {
		body   string
		status int
		answer []byte
	}
	var mu sync.Mutex
	seen := map[string]kept{}
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		mu.Lock()
		k, ok := seen[key]
		mu.Unlock()
		switch {
		case ok && k.body != string(raw):
			writeRaw(w, http.StatusConflict, `{"code":"CONFLICT","message":"Idempotency-Key has already been used with a different request body",`+
				`"details":{"reason":"ERR_IDEMPOTENCY_CONFLICT"}}`)
			return
		case ok:
			writeRaw(w, k.status, string(k.answer))
			return
		}
		rec := httptest.NewRecorder()
		h(rec, r)
		if rec.Code < 500 {
			mu.Lock()
			seen[key] = kept{body: string(raw), status: rec.Code, answer: rec.Body.Bytes()}
			mu.Unlock()
		}
		writeRaw(w, rec.Code, rec.Body.String())
	}
}
