package server

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/emma-community/emma-mcp/internal/toolerr"
)

// Identity is who the server acts as: the scope and permission level of its
// credentials, from emma.Client.Scope. The CLI's `emma whoami` also shows the
// context name and API URL; a tool leaves them out.
type Identity struct {
	CompanyID       string `json:"companyId" jsonschema:"the company's global UUID"`
	ProjectGroupID  string `json:"projectGroupId" jsonschema:"the project group's UUID"`
	ProjectID       string `json:"projectId" jsonschema:"the project's global UUID; every project-scoped tool acts in it"`
	PermissionLevel string `json:"permissionLevel" jsonschema:"READ, OPERATE or MANAGE; ordering, deleting and other writes need MANAGE"`
}

// noInput is the input of a tool that takes no arguments.
type noInput struct{}

func (t tools) whoami() entry {
	return typed(&mcp.Tool{
		Name:  "emma_whoami",
		Title: "Who am I",
		Description: "Show the company, project group and project the server acts in, and its permission level " +
			"(READ, OPERATE or MANAGE; writes need MANAGE). Call it first to check the credentials work.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(true)},
	}, t.handleWhoami)
}

func (t tools) handleWhoami(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, Identity, error) {
	c, err := t.src.Client(ctx)
	if err != nil {
		return toolerr.Result(err), Identity{}, nil
	}
	s, err := c.Scope(ctx)
	if err != nil {
		return toolerr.Result(err), Identity{}, nil
	}
	id := Identity{
		CompanyID: s.CompanyID.String(), ProjectGroupID: s.ProjectGroupID.String(), ProjectID: s.ProjectID.String(),
		PermissionLevel: s.PermissionLevel,
	}
	summary := fmt.Sprintf("Project %s · group %s · company %s · permission %s",
		id.ProjectID, id.ProjectGroupID, id.CompanyID, id.PermissionLevel)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}}, id, nil
}
