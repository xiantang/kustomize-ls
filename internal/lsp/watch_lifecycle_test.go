package lsp

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// Leave registration pending until the test decides whether to accept it.
type watchClient struct {
	*recordingClient
	reply     chan error
	requested chan struct{}
}

func (c *watchClient) RegisterCapability(ctx context.Context, params *protocol.RegistrationParams) error {
	if err := c.recordingClient.RegisterCapability(ctx, params); err != nil {
		return err
	}
	close(c.requested)
	return <-c.reply
}

// Drive real LSP requests while the registration is pending and after its
// response.
func TestWatchRegistrationLifecycle(t *testing.T) {
	for _, mode := range []string{"unsupported", "rejected", "accepted"} {
		t.Run(mode, func(t *testing.T) {
			testWatchRegistration(t, mode)
		})
	}
}

type watchLog chan struct{}

func (w watchLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "register file watching:") {
		close(w)
	}
	return len(p), nil
}

func testWatchRegistration(t *testing.T, mode string) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := net.Pipe()
	failed := make(watchLog)
	srv := New("test", log.New(failed, "", 0))
	go func() { _ = srv.Serve(ctx, a) }()
	client := &watchClient{
		requested:       make(chan struct{}),
		recordingClient: &recordingClient{diags: map[string][]protocol.Diagnostic{}, count: map[string]int{}},
		reply:           make(chan error, 1),
	}
	_, conn, dispatcher := protocol.NewClient(ctx, client, jsonrpc2.NewStream(b))
	defer conn.Close()
	defer close(client.reply)
	h := &harness{t: t, ctx: ctx, server: dispatcher, client: client.recordingClient}
	dynamic := mode != "unsupported"
	params := &protocol.InitializeParams{Capabilities: protocol.ClientCapabilities{
		Workspace: &protocol.WorkspaceClientCapabilities{
			DidChangeWatchedFiles: &protocol.DidChangeWatchedFilesClientCapabilities{DynamicRegistration: &dynamic},
		},
	}}
	params.WorkspaceFolders = protocol.NewNullable([]protocol.WorkspaceFolder{{URI: fileURI(root), Name: "root"}})
	params.InitializationOptions = protocol.LSPAny(`{"crdPaths":["schema*.yaml"]}`)
	result, err := dispatcher.Initialize(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	sync, ok := result.Capabilities.TextDocumentSync.(*protocol.TextDocumentSyncOptions)
	if !ok || sync.Save != protocol.Boolean(true) {
		t.Fatalf("expected didSave subscription, got %#v", result.Capabilities.TextDocumentSync)
	}
	if err := dispatcher.Initialized(ctx, &protocol.InitializedParams{}); err != nil {
		t.Fatal(err)
	}
	if dynamic {
		select {
		case <-client.requested:
		case <-ctx.Done():
			t.Fatal("no registration")
		}
	}

	widget := filepath.Join(root, "widget.yaml")
	text := "apiVersion: example.com/v1\nkind: Widget\nspec:\n  size: 1\n"
	h.open(widget, 1, text)
	check := func(present bool) {
		t.Helper()
		refs := h.references(root, widget, 0, 0)
		if (len(refs) != 0) != present || len(refs) > 1 {
			t.Errorf("expected references present=%t, got %v", present, refs)
		}
		got := h.hover(widget, 3, 3)
		if strings.Contains(got, "Number of widget replicas.") != present {
			t.Errorf("expected schema present=%t, got %q", present, got)
		}
	}
	manifest := filepath.Join(root, "kustomization.yaml")
	schema := filepath.Join(root, "schema.yaml")
	src, err := os.ReadFile(fixture(t, "crd/crds/widget.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	create := func() {
		t.Helper()
		if err := os.WriteFile(manifest, []byte("resources: [widget.yaml]\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(schema, src, 0644); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	create()
	check(true) // No notifications while registration is pending.
	switch mode {
	case "rejected":
		client.reply <- errors.New("watching unavailable")
		select {
		case <-failed:
		case <-ctx.Done():
			t.Fatal("registration rejection not processed")
		}
	case "accepted":
		before := srv.workspaceIndex()
		client.reply <- nil
		for srv.workspaceIndex() == before {
			select {
			case <-ctx.Done():
				t.Fatal("registration success not processed")
			case <-time.After(time.Millisecond):
			}
		}
	}
	check(true)
	for _, path := range []string{manifest, schema} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "accepted" {
		if err := dispatcher.DidChangeWatchedFiles(ctx, &protocol.DidChangeWatchedFilesParams{Changes: []protocol.FileEvent{
			{URI: fileURI(manifest), Type: protocol.FileChangeTypeDeleted},
			{URI: fileURI(schema), Type: protocol.FileChangeTypeDeleted},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	create()
	if mode == "accepted" {
		check(false) // The cached file lists still omit the two new files.
		if err := dispatcher.DidSave(ctx, &protocol.DidSaveTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(widget)}}); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
}

func TestInvalidateCRDFilesIsolatesLateExpansion(t *testing.T) {
	root := t.TempDir()
	srv := New("test", nil)
	srv.crdPaths = []string{"*.yaml"}
	srv.crdExpanded = make(map[string][]string)
	// Simulate a glob expansion finishing after the directory changes.
	inFlight := srv.crdExpanded
	srv.invalidateCRDFiles()
	inFlight[root] = []string{filepath.Join(root, "schema.yaml")}
	if got := srv.expandCRDPaths(t.Context(), root); len(got) != 0 {
		t.Fatalf("late expansion repopulated the active cache: %v", got)
	}
}
