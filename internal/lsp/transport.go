package lsp

import (
	"context"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// newConn wires s to stream like protocol.NewServer, with one difference in
// dispatch order.
//
// protocol.NewServer wraps every message in jsonrpc2.AsyncHandler, so a
// textDocument/definition request sent right after a didChange can run before
// the change is applied. Here lifecycle and text synchronization messages run
// inline on the read loop, in wire order, and only other requests are released
// to run concurrently. Every request therefore sees all earlier buffer updates.
func newConn(ctx context.Context, s protocol.Server, stream jsonrpc2.Stream) (context.Context, jsonrpc2.Conn, protocol.Client) {
	conn := jsonrpc2.NewConn(stream, jsonrpc2.WithCodec(codec{}))
	client := protocol.ClientDispatcher(conn)
	ctx = protocol.WithClient(ctx, client)
	conn.Go(ctx, ordered(protocol.ServerHandler(s, jsonrpc2.MethodNotFoundHandler)))
	return ctx, conn, client
}

// ordered dispatches inline methods on the read loop and everything else
// concurrently.
//
// Inline methods deliberately bypass the cancellation middleware.
// jsonrpc2.CancelHandler derives context.WithCancel from the request
// context, which starts a goroutine that reads the request. jsonrpc2 v1.0.1
// returns synchronously handled requests to a pool as soon as the handler
// returns, so that goroutine races with the pool reset (found by -race).
// Requests released with jsonrpc2.Async are never pooled, so concurrent
// requests are released first and only then pass through CancelHandler.
// Inline methods are notifications or instant lifecycle calls with nothing to
// cancel. $/cancelRequest itself is answered by protocol.CancelHandler
// without deriving a context.
func ordered(server jsonrpc2.Handler) jsonrpc2.Handler {
	cancellable := protocol.CancelHandler(server)
	return func(ctx context.Context, req *jsonrpc2.Request) (any, error) {
		switch m := req.Method(); {
		case m == protocol.MethodCancelRequest:
			return cancellable(ctx, req)
		case inline[m]:
			return server(ctx, req)
		default:
			jsonrpc2.Async(ctx)
			return cancellable(ctx, req)
		}
	}
}

// inline lists methods that must run in wire order. Their handlers only touch
// in-memory state and never call back into the client, so running them on the
// read loop cannot deadlock.
var inline = map[string]bool{
	protocol.MethodInitialize:                      true,
	protocol.MethodInitialized:                     true,
	protocol.MethodShutdown:                        true,
	protocol.MethodExit:                            true,
	protocol.MethodTextDocumentDidOpen:             true,
	protocol.MethodTextDocumentDidChange:           true,
	protocol.MethodTextDocumentDidClose:            true,
	protocol.MethodTextDocumentDidSave:             true,
	protocol.MethodWorkspaceDidChangeConfiguration: true,
	protocol.MethodWorkspaceDidChangeWatchedFiles:  true,
}

// codec mirrors the protocol package's unexported LSP codec: payloads go
// through the union-aware protocol.Marshal/Unmarshal, and raw messages pass
// through unchanged.
type codec struct{}

var _ jsonrpc2.Codec = codec{}

func (codec) Marshal(v any) ([]byte, error) {
	switch m := v.(type) {
	case jsonrpc2.RawMessage:
		if m == nil {
			return []byte("null"), nil
		}
		return m, nil
	case *jsonrpc2.RawMessage:
		if m == nil || *m == nil {
			return []byte("null"), nil
		}
		return *m, nil
	}
	return protocol.Marshal(v)
}

func (codec) Unmarshal(data []byte, v any) error {
	if p, ok := v.(*jsonrpc2.RawMessage); ok {
		*p = append(jsonrpc2.RawMessage(nil), data...)
		return nil
	}
	return protocol.Unmarshal(data, v)
}
