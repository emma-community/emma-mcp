package planfile

// Copied from emma-cli-v3 internal/planfile/planfile.go (Request,
// defaultLineField, attributeList, PlanRequest, findPlaceholder) and
// internal/planfile/scalar.go (CheckKeys, checkKeys, join, jsonFields) at
// origin/main 873f642, where they are unchanged since ec5c3bd.
// Adapted: the plan arrives as the JSON object of a tool argument, so there
// is no file to read and no --set to apply (Read, Parse, Load, set.go and
// byKey are left out), and the placeholder refusal says to fill the value in
// the plan argument rather than with --set; errors name "plan", the
// argument, not "plan file". The plan's numbers are read as json.Number,
// so a value is sent with the digits the client wrote (a float64 keeps
// about 17) and [Stringify] can send them as text.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Request turns a document into the SDK's plan check request: attribute maps
// become [{attributeKey, value}] lists sorted by key, a line without an
// ephemeralId gets one from mint, and one without an operationType is a
// CREATE. It refuses a document that still holds a placeholder, names no
// plan or no product line, or has a field the SDK does not know. doc is
// changed in place.
func Request(doc map[string]any, mint func() uuid.UUID) (emma.PlanCheckRequest, error) {
	var req emma.PlanCheckRequest
	if p, ok := findPlaceholder(doc, ""); ok {
		return req, fmt.Errorf("plan: %s is still the placeholder %q: fill it in the plan (emma_product_template lists it in needs)",
			p.path, p.value)
	}
	if err := CheckKeys(doc, req, "plan"); err != nil {
		return req, err
	}
	lines, ok := doc["products"].([]any)
	if !ok || len(lines) == 0 {
		return req, errors.New("plan: products must be a list of at least one product line")
	}
	for i, l := range lines {
		line, ok := l.(map[string]any)
		if !ok {
			return req, fmt.Errorf("plan: products[%d] is not an object", i)
		}
		for _, k := range []string{"attributes", "operationAttributes"} {
			if m, ok := line[k].(map[string]any); ok {
				line[k] = attributeList(m)
			}
		}
		if err := defaultLineField(line, i, "ephemeralId", func() string { return mint().String() }); err != nil {
			return req, err
		}
		if err := defaultLineField(line, i, "operationType", func() string { return string(broker.StageableOperationTypeCREATE) }); err != nil {
			return req, err
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return req, fmt.Errorf("plan: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("plan: %w", err)
	}
	if strings.TrimSpace(req.Name) == "" {
		return req, errors.New("plan: name is required (the plan's name)")
	}
	for i, p := range req.Products {
		if p.ProductKey == "" {
			return req, fmt.Errorf("plan: products[%d].productKey is required", i)
		}
	}
	return req, nil
}

// defaultLineField gives line its field when it has none; a field that is
// there but null or empty is an error, not a request for the default (C19).
func defaultLineField(line map[string]any, i int, field string, def func() string) error {
	v, ok := line[field]
	if !ok {
		line[field] = def()
		return nil
	}
	if s, isStr := v.(string); v == nil || isStr && strings.TrimSpace(s) == "" {
		return fmt.Errorf("plan: products[%d].%s is empty: leave it out to get the default", i, field)
	}
	return nil
}

func attributeList(m map[string]any) []any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{"attributeKey": k, "value": m[k]})
	}
	return out
}

// PlanRequest is the request that saves the plan req checks.
func PlanRequest(req emma.PlanCheckRequest) emma.PlanRequest {
	products := req.Products
	return emma.PlanRequest{Name: req.Name, Description: req.Description, PresetId: req.PresetId, Products: &products}
}

type placeholder struct{ path, value string }

// findPlaceholder walks v depth first, maps in key order, and returns the
// first placeholder with its path.
func findPlaceholder(v any, path string) (placeholder, bool) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if found, ok := findPlaceholder(t[k], p); ok {
				return found, true
			}
		}
	case []any:
		for i, e := range t {
			if found, ok := findPlaceholder(e, fmt.Sprintf("%s[%d]", path, i)); ok {
				return found, true
			}
		}
	default:
		if IsPlaceholder(v) {
			return placeholder{path: path, value: v.(string)}, true
		}
	}
	return placeholder{}, false
}

// CheckKeys refuses a key of doc that matches a field of the Go type of like
// only ignoring case: encoding/json would match it, the platform's own
// contract is case sensitive (C20). what names the document in errors.
// Values that are not shaped like the type, and maps of data such as
// attributes, are not descended into.
func CheckKeys(doc map[string]any, like any, what string) error {
	return checkKeys(doc, reflect.TypeOf(like), what, "")
}

func checkKeys(v any, t reflect.Type, what, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch val := v.(type) {
	case map[string]any:
		if t.Kind() != reflect.Struct {
			return nil
		}
		fields := jsonFields(t)
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := fields[k]; ok {
				if err := checkKeys(val[k], fields[k], what, join(path, k)); err != nil {
					return err
				}
				continue
			}
			for name := range fields {
				if strings.EqualFold(name, k) {
					where := ""
					if path != "" {
						where = path + ": "
					}
					return fmt.Errorf("%s: %sfield %q must be written %q (field names are case sensitive)", what, where, k, name)
				}
			}
		}
	case []any:
		if t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
			return nil
		}
		for i, e := range val {
			if err := checkKeys(e, t.Elem(), what, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// jsonFields maps the JSON names of t's exported fields to their types.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		// encoding/json promotes the fields of an embedded struct even when
		// its type is unexported.
		if !f.IsExported() && (!f.Anonymous || f.Type.Kind() != reflect.Struct) {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			if f.Anonymous && f.Type.Kind() == reflect.Struct {
				for k, ft := range jsonFields(f.Type) {
					out[k] = ft
				}
				continue
			}
			name = f.Name
		}
		out[name] = f.Type
	}
	return out
}
