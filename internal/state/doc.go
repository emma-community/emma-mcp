// Package state reads what a project holds and what it ordered: plans,
// presets, product instances and orders, for the tools that read them
// (emma_plan_get, emma_instance_get, emma_order_wait, …), and writes them for
// the write tools: plan orders (PlaceOrder), preset creates (CreatePreset),
// day-2 orders (Act) and how a write whose outcome is unknown is reported.
//
// Copied from emma-cli-v3 (origin/main ec5c3bd) and kept close to it, so
// that the two can be compared line by line (the CLI's logic is copied, not
// shared): each file names the CLI file and commit it comes
// from. Left out: the cobra commands, table rendering, prompts and the
// CLI's --wait after a write (emma_order_wait follows an order).
// Hand-written for the MCP server: the progress hook of [Wait].
package state
