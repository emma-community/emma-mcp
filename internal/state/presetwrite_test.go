package state

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestPresetRequest_Dropped: a nested field the SDK lacks is refused unless
// its value is one an encoding may omit; the CLI's rule.
func TestPresetRequest_Dropped(t *testing.T) {
	doc := func(extra any) map[string]any {
		return map[string]any{"presetKey": "k", "presetType": "ORDER_TEMPLATE", "name": "n",
			"definition": map[string]any{"products": []any{map[string]any{"productKey": "network", "scopeType": "project",
				"productId": uuid.NewString(), "nodeVersionIds": []any{uuid.NewString()}, "extra": extra}}}}
	}
	for _, empty := range []any{nil, "", false, float64(0), []any{}, map[string]any{}} {
		if _, err := PresetRequest(doc(empty), uuid.New); err != nil {
			t.Errorf("%#v: %v", empty, err)
		}
	}
	for _, set := range []any{"x", true, float64(1), []any{1}, map[string]any{"a": 1}, int64(1)} {
		if _, err := PresetRequest(doc(set), uuid.New); err == nil || !strings.Contains(err.Error(), `unknown field "definition.products[0].extra"`) {
			t.Errorf("%#v: %v", set, err)
		}
	}
}
