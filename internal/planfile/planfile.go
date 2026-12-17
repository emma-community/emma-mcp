// Package planfile builds starter plan files: a CREATE line of one product
// and a line for every product the platform says it needs, linked as the
// platform states it (emma_product_template), and the price request of such
// a file (emma_cheapest).
//
// Copied from emma-cli-v3 internal/planfile (origin/main ec5c3bd) and kept
// close to it, so that the two can be compared line by line (the CLI's
// logic is copied, not shared). Copied: template.go, topology.go,
// lookup.go and schema.go, from planfile.go the placeholder rule below,
// and into request.go the plan reader (planfile.go Request, scalar.go
// CheckKeys; at origin/main 873f642), and typed.go (origin/main 873f642);
// template.go and lookup.go since at branch no-tickets/sdk-v0.4.0 cfea2f6
// (configuration links).
// Left out, because a tool takes JSON arguments: reading and --set-editing plan files (Read, Parse, Load,
// set.go, the YAML of scalar.go) and the commented YAML a person reads
// (template.go Commented, Describe, Constraints; topology.go File.Set).
// Hand-written for the MCP server: root.go.
//
// A plan file is the SDK's plan request with three conveniences:
//
//	name: my-network               # the plan's name (required)
//	products:                      # the product lines (at least one)
//	  - productKey: network
//	    operationType: CREATE      # default CREATE
//	    ephemeralId: …             # optional: minted when absent
//	    attributes:                # a map of key: value
//	      name: my-network
package planfile

import "strings"

// placeholderPrefix starts every value a starter plan file leaves for the
// user to fill in, for example "<required: string>".
const placeholderPrefix = "<required"

// IsPlaceholder reports whether v is a template placeholder.
func IsPlaceholder(v any) bool {
	s, ok := v.(string)
	return ok && strings.HasPrefix(s, placeholderPrefix) && strings.HasSuffix(s, ">")
}
