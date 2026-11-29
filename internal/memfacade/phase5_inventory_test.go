package memfacade

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestP5InvUnknownSectionIsToolError(t *testing.T) {
	ts := newTestServer(t, writeProjection(t, happySections()))
	cs := connect(t, ts.URL, testToken)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_external_context",
		Arguments: map[string]any{"section": "missing.md"},
	})
	if err != nil {
		t.Fatalf("unknown section must be returned as a tool error, not transport error: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("unknown section must be a tool error, got res=%+v", res)
	}
}
