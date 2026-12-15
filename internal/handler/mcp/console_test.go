package mcp

import (
	"context"
	"testing"

	"github.com/egladman/magus/internal/service/console"
	"github.com/egladman/magus/libs/spell"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConsoleTool(t *testing.T) {
	t.Parallel()

	tool := &consoleTool{host: "127.0.0.1:7391"}
	resp, err := tool.Invoke(context.Background(), spell.InvokeRequest{Params: map[string]any{
		"app":    "activity",
		"reason": "show the completed run",
	}})
	require.NoError(t, err)
	got, ok := resp.Data.(console.Presentation)
	require.True(t, ok)
	// The open command is built from the signed-in link, which this test does not pin.
	assert.Equal(t, console.Presentation{
		URL:         "http://127.0.0.1:7391/console/activity/",
		App:         "activity",
		Reason:      "show the completed run",
		OpenCommand: got.OpenCommand,
	}, got)
}

func TestConsoleToolRejectsDisabledConsole(t *testing.T) {
	t.Parallel()

	tool := &consoleTool{host: "127.0.0.1:7391", unavailable: "console.enabled is false"}
	_, err := tool.Invoke(context.Background(), spell.InvokeRequest{})
	require.EqualError(t, err, "mcp: console presentation is unavailable because console.enabled is false")
}
