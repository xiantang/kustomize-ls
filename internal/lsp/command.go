package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"

	"github.com/xiantang/kustomize-ls/internal/render"
	"github.com/xiantang/kustomize-ls/internal/uri"
)

// CommandBuild renders a kustomization. Its single argument is the URI of a
// kustomization file or directory; the result is the rendered YAML string.
const CommandBuild = "kustomize-ls.build"

// buildTimeout bounds one render. Rendering is local and plugin-free, so
// this only guards against pathological inputs.
const buildTimeout = 60 * time.Second

// ExecuteCommand runs a server command.
func (s *Server) ExecuteCommand(ctx context.Context, params *protocol.ExecuteCommandParams) (protocol.LSPAny, error) {
	if params.Command != CommandBuild {
		return nil, jsonrpc2.Errorf(jsonrpc2.InvalidParams, "unknown command %q", params.Command)
	}
	if len(params.Arguments) != 1 {
		return nil, jsonrpc2.Errorf(jsonrpc2.InvalidParams, "%s takes one argument: a kustomization URI", CommandBuild)
	}
	var target string
	if err := json.Unmarshal(params.Arguments[0], &target); err != nil {
		return nil, jsonrpc2.Errorf(jsonrpc2.InvalidParams, "%s: argument must be a URI string: %v", CommandBuild, err)
	}
	path, err := uri.ToPath(target)
	if err != nil {
		return nil, jsonrpc2.Errorf(jsonrpc2.InvalidParams, "%s: %v", CommandBuild, err)
	}

	ctx, cancel := context.WithTimeoutCause(ctx, buildTimeout, fmt.Errorf("kustomize build: timed out after %s", buildTimeout))
	defer cancel()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	// Return promptly even if krusty is inside a non-interruptible transform.
	ch := make(chan buildResult, 1)
	go func() {
		out, err := render.Build(ctx, path, s.store)
		ch <- buildResult{out, err}
	}()
	return awaitBuild(ctx, ch)
}

type buildResult struct {
	out []byte
	err error
}

func awaitBuild(ctx context.Context, ch <-chan buildResult) (protocol.LSPAny, error) {
	select {
	case r := <-ch:
		return r.response(ctx)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (r buildResult) response(ctx context.Context) (protocol.LSPAny, error) {
	// Both select cases may have been ready. Cancellation takes precedence.
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if r.err != nil {
		return nil, jsonrpc2.Errorf(jsonrpc2.InternalError, "kustomize build: %v", r.err)
	}
	b, err := json.Marshal(string(r.out))
	if err != nil {
		return nil, err
	}
	return protocol.LSPAny(b), nil
}
