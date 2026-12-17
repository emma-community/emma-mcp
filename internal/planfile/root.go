package planfile

// Hand-written for emma-mcp, not copied: what the template tool needs of a
// [File] beyond the CLI's API. SetRoot stands in for the CLI's
// File.Set(expr, true), whose expression syntax a tool does not need: its
// values arrive as JSON.

import "fmt"

// SetRoot sets key on the product's line to v, adding it when the line lacks
// it, before the topology is added: the platform then resolves the other
// lines from it (a volume's size from the machine's compute type).
func (f *File) SetRoot(key string, v any) { f.SetRootFrom(key, v, "attributes") }

// SetRootFrom sets key on the product line to v, which came from from. A
// number for an attribute the product types as a string is set as its
// text, as the CLI's File.Set does (topology.go, origin/main 873f642) and
// [Stringify] does for a plan.
func (f *File) SetRootFrom(key string, v any, from string) {
	if isNumber(v) && f.meta[0].def(key).ValueType == attrString {
		v = numberText(v)
	}
	attrs := &f.Products[0].Attributes
	for i, at := range *attrs {
		if at.Key == key {
			(*attrs)[i].Value = v
			f.meta[0].filled[key] = from
			return
		}
	}
	*attrs = append(*attrs, Attr{key, v})
	f.meta[0].filled[key] = from
}

// Require makes key a value the product line still needs when it has
// none: a placeholder that says what it wants, which [File.Needs] lists and
// [Request] refuses to send. A value already there is kept.
func (f *File) Require(key, want string) {
	if f.Products[0].Attributes.has(key) {
		return
	}
	f.Products[0].Attributes = append(f.Products[0].Attributes, Attr{key, placeholderPrefix + ": " + want + ">"})
}

// RequireOn makes key a value every line of productKey still needs when
// the line has none, as [File.Require] does for the product's line.
func (f *File) RequireOn(productKey, key, want string) {
	for i := range f.Products {
		if l := &f.Products[i]; l.ProductKey == productKey && !l.Attributes.has(key) {
			l.Attributes = append(l.Attributes, Attr{key, placeholderPrefix + ": " + want + ">"})
		}
	}
}

// Reused are the running instances the file links to instead of creating
// them: chosen by the platform or by a --use (the tool's use).
func (f *File) Reused() []Reuse { return f.reused }

// Need is a value of the file that is still a placeholder: the plan cannot
// be sent until it is replaced.
type Need struct {
	// Path addresses the value: products[N].attributes.KEY.
	Path string `json:"path" jsonschema:"where the value goes: products[N].attributes.KEY"`
	// ProductKey is the product of line N.
	ProductKey string `json:"productKey" jsonschema:"the product of the line"`
	// Attribute is the attribute key.
	Attribute string `json:"attribute" jsonschema:"the attribute key"`
	// Expect is the placeholder: the value's type and, when there are a
	// few, the values it may take.
	Expect string `json:"expect" jsonschema:"the placeholder: <required: TYPE> or <required: TYPE, one of A|B>"`
	// Role says what the line is for.
	Role string `json:"role" jsonschema:"what the line is for: the product asked for, created with products[N], needed by products[N]"`
}

// Needs lists the placeholders of f, line by line, in attribute order;
// never nil.
func (f *File) Needs() []Need {
	out := []Need{}
	for i, l := range f.Products {
		for _, at := range l.Attributes {
			if s, ok := at.Value.(string); ok && IsPlaceholder(s) {
				out = append(out, Need{
					Path: fmt.Sprintf("products[%d].attributes.%s", i, at.Key), ProductKey: l.ProductKey,
					Attribute: at.Key, Expect: s, Role: f.role(i),
				})
			}
		}
	}
	return out
}
