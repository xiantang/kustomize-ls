package lsp

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

func TestCanceledRequestDiscardsResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer b.Close()
	deadline, _ := ctx.Deadline()
	_ = b.SetDeadline(deadline)
	conn := jsonrpc2.NewConn(jsonrpc2.NewStream(a))
	defer conn.Close()
	started := make(chan struct{})
	conn.Go(ctx, ordered(func(ctx context.Context, req *jsonrpc2.Request) (any, error) {
		close(started)
		<-ctx.Done()
		return "partial", nil
	}))
	stream := jsonrpc2.NewStream(b)
	if _, err := stream.Write(ctx, jsonrpc2.NewCall(jsonrpc2.NewNumberID(7), protocol.MethodTextDocumentReferences, nil)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := stream.Write(ctx, jsonrpc2.NewNotification(protocol.MethodCancelRequest, jsonrpc2.RawMessage(`{"id":7}`))); err != nil {
		t.Fatal(err)
	}
	msg, _, err := stream.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resp, ok := msg.(*jsonrpc2.Response); !ok || !errors.Is(resp.Err(), protocol.ErrRequestCancelled) {
		t.Fatalf("expected cancellation, got %+v", msg)
	}
}
