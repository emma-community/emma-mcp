package state

// Copied from emma-cli-v3 internal/cli/preset.go at origin/main b5a4a09
// (internal/ unchanged since ec5c3bd): readPreset, dropped, isEmpty,
// presetCreateFailed and the default scope of preset create. Adapted: the
// preset arrives as the JSON object of a tool argument, so there is no file
// to read or YAML to parse; errors name "preset", the argument.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/preset"

	"github.com/emma-community/emma-mcp/internal/errclass"
	"github.com/emma-community/emma-mcp/internal/planfile"
)

// PresetRequest reads a preset document into the SDK's request, strictly,
// and mints the missing product ephemeral ids.
func PresetRequest(doc map[string]any, mint func() uuid.UUID) (emma.PresetRequest, error) {
	var req emma.PresetRequest
	if err := planfile.CheckKeys(doc, req, "preset"); err != nil {
		return req, errclass.Usagef("%v", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return req, errclass.Usagef("preset: %v", err)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, errclass.Usagef("preset: %v", err)
	}
	// The request type decodes itself leniently (it carries a union), so
	// unknown fields are found by encoding it again: a key of the document
	// with a value that the encoding lacks was dropped.
	back, err := json.Marshal(req)
	if err != nil {
		return req, errclass.Usagef("preset: %v", err)
	}
	var again any
	_ = json.Unmarshal(back, &again)
	var asRead any
	_ = json.Unmarshal(raw, &asRead)
	if path := dropped(asRead, again, ""); path != "" {
		return req, errclass.Usagef("preset: unknown field %q", path)
	}
	for i := range req.Definition.Products {
		if req.Definition.Products[i].EphemeralId == uuid.Nil {
			req.Definition.Products[i].EphemeralId = mint()
		}
	}
	return req, nil
}

// dropped returns the path of the first key of file that has a value but
// is missing from encoded, or "".
func dropped(file, encoded any, path string) string {
	switch f := file.(type) {
	case map[string]any:
		e, _ := encoded.(map[string]any)
		keys := make([]string, 0, len(f))
		for k := range f {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub := k
			if path != "" {
				sub = path + "." + k
			}
			ev, ok := e[k]
			if !ok && !isEmpty(f[k]) {
				return sub
			}
			if p := dropped(f[k], ev, sub); p != "" {
				return p
			}
		}
	case []any:
		e, _ := encoded.([]any)
		for i, v := range f {
			var ev any
			if i < len(e) {
				ev = e[i]
			}
			if p := dropped(v, ev, fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	}
	return ""
}

// isEmpty reports whether a JSON value is one an encoding may omit.
func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case float64:
		return t == 0
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

// CreatePreset saves req, placed in the client's project when it names no
// scope, under a fresh idempotency key.
func CreatePreset(ctx context.Context, c *emma.Client, req emma.PresetRequest) (*emma.Preset, error) {
	if req.ScopeLevel == nil && req.ScopeId == nil {
		sc, err := c.Scope(ctx)
		if err != nil {
			return nil, err
		}
		level, id := preset.PROJECT, sc.ProjectID.String()
		req.ScopeLevel, req.ScopeId = &level, &id
	}
	p, err := c.Presets().Create(ctx, req, emma.WithIdempotencyKey(uuid.New()))
	if err != nil {
		return nil, presetCreateFailed(err, req.PresetKey)
	}
	return p, nil
}

// presetCreateFailed adds to a preset create whose outcome is unknown the
// presetKey and how to recover: the preset may exist, and creating it again
// meets the permanent presetKey uniqueness (409), so look first.
func presetCreateFailed(err error, presetKey string) error {
	var placement *emma.PlacementError
	if !errors.As(err, &placement) {
		return err
	}
	return &errclass.Annotated{Err: err, Extra: map[string]any{"presetKey": presetKey},
		Note: fmt.Sprintf("the preset may have been saved: check emma_presets_list with key %s and compare it with yours; do not create it again blindly", presetKey)}
}
