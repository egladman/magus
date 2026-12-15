package mcp

import (
	"context"
	"fmt"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/service/console"
	"github.com/egladman/magus/libs/spell"
)

// consoleTool returns a local console link. The MCP client decides how to show it.
type consoleTool struct {
	host        string
	unavailable string
}

func (t *consoleTool) Name() string { return hint.ToolConsole.String() }

func (t *consoleTool) Invoke(_ context.Context, req spell.InvokeRequest) (spell.InvokeResponse, error) {
	if t.unavailable != "" {
		return spell.InvokeResponse{}, fmt.Errorf("mcp: console presentation is unavailable because %s", t.unavailable)
	}
	p, err := console.Present(t.host, paramString(req.Params, "app", ""), paramString(req.Params, "reason", ""))
	if err != nil {
		return spell.InvokeResponse{}, err
	}
	return spell.InvokeResponse{Data: p}, nil
}

var _ spell.Driver = (*consoleTool)(nil)
