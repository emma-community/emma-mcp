// Package server builds the emma MCP server: its identity and its tools.
//
// Every tool is an [entry] of [catalog]: its definition (name, description,
// annotations) and its typed handler. [New] registers the entries that the
// [Options] let through; with ReadOnly only the tools annotated readOnlyHint
// are registered, so a client of a read-only server never sees a write tool.
package server

import (
	"fmt"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/auth"
	"github.com/emma-community/emma-mcp/internal/buildinfo"
	"github.com/emma-community/emma-mcp/internal/planfile"
	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// Name is the server's name in its MCP implementation info (serverInfo),
// in the reverse-DNS namespace/name form the Server Card and the MCP
// Registry require. It is not the binary's name, which stays emma-mcp.
const Name = "ms.emma/mcp"

// Title is the server's human-readable name in serverInfo.
const Title = "emma"

// instructions are the server's instructions to the agent.
const instructions = `Tools for the emma cloud platform's customer API (new architecture).
Every call acts as the credentials the server was started with; emma_whoami says whose.
To order a product: emma_cheapest (or emma_compute_types) picks a place and a compute type,
emma_product_template turns them into a plan with its whole topology, and its needs say what is still to fill;
emma_plan_check prices it without saving, emma_plan_create saves it with its price and projectionToken,
and emma_plan_order orders it: that is PAID, so show the user the price and get their consent first.
To follow what exists: emma_instances_list and emma_instance_get (with the operations possible now),
emma_orders_list, emma_order_get, and emma_order_wait for an order that still runs (call it again while done is false).
A failed call is an error result with structuredContent {code, message, hint, details}: follow the hint.`

// Options select what the server exposes.
type Options struct {
	// ReadOnly hides every tool that is not annotated readOnlyHint.
	ReadOnly bool

	// wait tunes emma_order_wait (tests).
	wait waitTuning
}

// entry is one tool: its definition and how to register it on a server.
type entry struct {
	tool *mcp.Tool
	add  func(s *mcp.Server, t *mcp.Tool)
	// input returns a copy of the input schema the tool is registered
	// with: its own, or the one the go-sdk infers from In.
	input func() (*jsonschema.Schema, error)
	// inProject marks a tool that can call a project-scoped route: in
	// remote mode it takes a project argument.
	inProject bool
}

// scoped marks e as acting in a project.
func (e entry) scoped() entry {
	e.inProject = true
	return e
}

// typed makes the entry of a typed tool: the input schema is inferred from
// In, the output schema allows Out, cut to its top levels by
// [toolerr.Shallow], or a [toolerr.Error]; structuredContent is filled
// from the output, the full object. It panics when Out is not a struct, as
// [mcp.AddTool] does for a schema it cannot infer: a programming error that
// every test of the catalog meets.
func typed[In, Out any](t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) entry {
	out, err := jsonschema.For[Out](schemaOptions)
	if err == nil {
		t.OutputSchema, err = toolerr.OutputSchema(toolerr.Shallow(out))
	}
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", t.Name, err))
	}
	input := func() (*jsonschema.Schema, error) {
		if own, ok := t.InputSchema.(*jsonschema.Schema); ok && own != nil {
			return own.CloneSchemas(), nil
		}
		// As mcp.AddTool infers it.
		return jsonschema.ForType(reflect.TypeFor[In](), &jsonschema.ForOptions{})
	}
	return entry{tool: t, add: func(s *mcp.Server, t *mcp.Tool) { mcp.AddTool(s, t, h) }, input: input}
}

// schemaOptions infer the schemas of the SDK's types as they encode: a
// UUID is a string, not the 16-byte array it is in Go, and a plan line's
// attributes are one object (planfile.Attrs encodes itself so). A value
// of any JSON type (an attribute value) is the empty schema {}, not the
// bare true the inference writes, which the MCP Inspector reports as not
// portable.
var schemaOptions = &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
	reflect.TypeFor[any]():            {Description: "any JSON value"},
	reflect.TypeFor[uuid.UUID]():      {Type: "string", Format: "uuid"},
	reflect.TypeFor[planfile.Attrs](): {Type: "object", Description: "attribute key to value, in the product's order"},
}}

// readOnly reports whether the tool is annotated readOnlyHint. A tool
// without annotations counts as a write.
func (e entry) readOnly() bool {
	return e.tool.Annotations != nil && e.tool.Annotations.ReadOnlyHint
}

// catalog returns every tool of the server, in the order they are listed.
func catalog(src auth.Source) []entry { return tools{src: src}.entries() }

// entries are the tools of t, in the order they are listed.
func (t tools) entries() []entry {
	return []entry{
		t.whoami(),
		t.productsList(),
		t.productGet().scoped(),
		t.productTemplate().scoped(),
		t.computeTypes().scoped(),
		t.cheapest().scoped(),
		t.providerAccounts().scoped(),
		t.plansList().scoped(),
		t.planGet().scoped(),
		t.planCheck().scoped(),
		t.planCreate().scoped(),
		t.planOrder().scoped(),
		t.planDelete().scoped(),
		t.presetsList(),
		t.presetGet(),
		t.presetCreate().scoped(),
		t.presetDelete(),
		t.instancesList().scoped(),
		t.instanceGet().scoped(),
		t.instanceAction().scoped(),
		t.instanceDelete().scoped(),
		t.ordersList().scoped(),
		t.orderGet().scoped(),
		t.orderWait().scoped(),
	}
}

// visible returns the entries a server with opts registers: all of them, or
// with ReadOnly only the read-only ones.
func visible(all []entry, opts Options) []entry {
	if !opts.ReadOnly {
		return all
	}
	out := make([]entry, 0, len(all))
	for _, e := range all {
		if e.readOnly() {
			out = append(out, e)
		}
	}
	return out
}

// New returns the MCP server whose tools act through src.
func New(src auth.Source, opts Options) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Title: Title, Version: buildinfo.Version()},
		&mcp.ServerOptions{Instructions: instructions})
	for _, e := range visible(tools{src: src, wait: opts.wait}.entries(), opts) {
		e.add(s, e.tool)
	}
	return s
}

// tools holds what the tool handlers need.
type tools struct {
	src  auth.Source
	wait waitTuning
	// dir is the remote source; nil in local mode.
	dir auth.Directory
}
