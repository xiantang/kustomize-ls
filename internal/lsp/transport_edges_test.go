package lsp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

func TestLifecycleDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := net.Pipe()
	deadline, _ := ctx.Deadline()
	_ = b.SetDeadline(deadline)
	_, server, _ := newConn(ctx, New("test", nil), jsonrpc2.NewStream(a))
	defer server.Close()
	_, client, _ := protocol.NewClient(ctx, &recordingClient{}, jsonrpc2.NewStream(b))
	defer client.Close()
	call := func(method string, code jsonrpc2.Code) {
		t.Helper()
		_, err := client.Call(ctx, method, jsonrpc2.RawMessage(`{}`), nil)
		var want error
		if code != 0 {
			want = jsonrpc2.NewError(code, "")
		}
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", method, err, want)
		}
	}
	notify := func(method string) {
		t.Helper()
		if err := client.Notify(ctx, method, jsonrpc2.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	notify("initialized")
	call("shutdown", jsonrpc2.ServerNotInitialized)
	call("initialize", 0)
	call("initialize", jsonrpc2.InvalidRequest)
	call("initialized", jsonrpc2.InvalidRequest)
	notify("initialized")
	notify("initialized")
	notify("$/setTrace")
	notify("shutdown")
	call("exit", jsonrpc2.InvalidRequest)
	call("shutdown", 0)
	notify("initialized")
	call("shutdown", jsonrpc2.InvalidRequest)
}

func TestServeBufferedExit(t *testing.T) {
	const exit = `{"jsonrpc":"2.0","method":"exit"}`
	for _, tc := range []struct {
		input string
		want  error
	}{
		{"", nil},
		{fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(exit), exit), ErrExitWithoutShutdown},
	} {
		stream := struct {
			io.ReadCloser
			io.Writer
		}{io.NopCloser(strings.NewReader(tc.input)), io.Discard}
		if err := New("test", nil).Serve(t.Context(), stream); !errors.Is(err, tc.want) {
			t.Errorf("Serve(%q) = %v, want %v", tc.input, err, tc.want)
		}
	}
}

func TestCodecRawMessages(t *testing.T) {
	c := codec{}
	const payload = `{"key": [1, 2]}`
	buf := []byte(payload)
	var raw, empty jsonrpc2.RawMessage
	if err := c.Unmarshal(buf, &raw); err != nil {
		t.Fatal(err)
	}
	clear(buf) // The transport may reuse its input buffer.
	for _, tc := range []struct {
		value any
		want  string
	}{
		{raw, payload}, {&raw, payload}, {empty, "null"}, {&empty, "null"}, {(*jsonrpc2.RawMessage)(nil), "null"},
	} {
		if got, err := c.Marshal(tc.value); err != nil || string(got) != tc.want {
			t.Errorf("Marshal(%T) = %q, %v; want %s", tc.value, got, err, tc.want)
		}
	}
	var p protocol.DidChangeTextDocumentParams
	if err := c.Unmarshal([]byte(`{"contentChanges":[{"text":"new"}]}`), &p); err != nil || len(p.ContentChanges) != 1 {
		t.Fatalf("decode changes: %+v, %v", p, err)
	}
	if change, ok := p.ContentChanges[0].(*protocol.TextDocumentContentChangeWholeDocument); !ok || change.Text != "new" {
		t.Errorf("decoded change = %#v", p.ContentChanges[0])
	}
}

func TestWorkspaceRootFallbacks(t *testing.T) {
	if got := workspaceRoots(nil); len(got) != 0 {
		t.Fatalf("nil params: %v", got)
	}
	root := fileURI("/uri")
	p := &protocol.InitializeParams{
		WorkspaceFolders: protocol.NewNullable([]protocol.WorkspaceFolder{{URI: "untitled:folder"}}),
		RootURI:          &root, RootPath: protocol.NewNullable("/old/../path"),
	}
	if got := workspaceRoots(p); !slices.Equal(got, []string{"/uri"}) {
		t.Errorf("rootUri fallback: %v", got)
	}
	root = "untitled:root"
	if got := workspaceRoots(p); !slices.Equal(got, []string{"/path"}) {
		t.Errorf("rootPath fallback: %v", got)
	}
}
