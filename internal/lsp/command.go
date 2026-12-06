package lsp

import (
	"context"
	"encoding/json"
	"errors"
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

	type result struct {
		out []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		out, err := render.Build(path, s.store)
		ch <- result{out, err}
	}()
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, jsonrpc2.Errorf(jsonrpc2.InternalError, "kustomize build: %v", r.err)
		}
		b, err := json.Marshal(string(r.out))
		if err != nil {
			return nil, err
		}
		return protocol.LSPAny(b), nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("kustomize build: timed out after %s", buildTimeout)
		}
		return nil, ctx.Err()
	}
}
