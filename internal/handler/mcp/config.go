package mcp

import (
	"context"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/spell"
)

type configTool struct {
	cfg config.Config
}

func (t *configTool) Name() string { return hint.ToolConfig.String() }

func (t *configTool) Invoke(_ context.Context, _ spell.InvokeRequest) (spell.InvokeResponse, error) {
	return spell.InvokeResponse{Data: t.cfg}, nil
}

var _ spell.Driver = (*configTool)(nil)
