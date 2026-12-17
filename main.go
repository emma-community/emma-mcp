// Command emma-mcp is the MCP server for the emma cloud platform.
package main

import (
	"os"

	"github.com/emma-community/emma-mcp/internal/cmd"
)

func main() { os.Exit(cmd.Main()) }
