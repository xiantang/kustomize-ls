package lsp

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.lsp.dev/protocol"
)

func TestBuildCommandRespectsCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	out, err := New("test", nil).ExecuteCommand(ctx, &protocol.ExecuteCommandParams{
		Command:   CommandBuild,
		Arguments: []protocol.LSPAny{protocol.LSPAny(`"file:///workspace/kustomization.yaml"`)},
	})
	if out != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected caller's deadline error, got %q, %v", out, err)
	}
}
