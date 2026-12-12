package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/uri"
)

// harness runs a real Server over an in-memory pipe and drives it through
// the go.lsp.dev client dispatcher, exercising the full JSON-RPC path.
type harness struct {
	t      *testing.T
	ctx    context.Context
	server protocol.Server // client-side dispatcher to the server
	client *recordingClient
	done   chan error
}

// recordingClient records textDocument/publishDiagnostics notifications.
type recordingClient struct {
	protocol.UnimplementedClient
	mu    sync.Mutex
	diags map[string][]protocol.Diagnostic // path -> latest diagnostics
	count map[string]int                   // path -> number of publishes
	regs  []protocol.Registration
}

func (c *recordingClient) RegisterCapability(_ context.Context, p *protocol.RegistrationParams) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.regs = append(c.regs, p.Registrations...)
	return nil
}

func (c *recordingClient) PublishDiagnostics(_ context.Context, p *protocol.PublishDiagnosticsParams) error {
	path, err := uri.ToPath(string(p.URI))
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.diags[path] = p.Diagnostics
	c.count[path]++
	return nil
}

// waitDiagnostics waits until the latest diagnostics for path satisfy ok.
func (h *harness) waitDiagnostics(path string, ok func([]protocol.Diagnostic) bool) []protocol.Diagnostic {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.client.mu.Lock()
		d, seen := h.client.diags[path]
		h.client.mu.Unlock()
		if seen && ok(d) {
			return d
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("diagnostics for %s: timed out; last %+v", path, d)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newHarness(t *testing.T, roots ...string) *harness {
	t.Helper()
	return newHarnessWith(t, nil, roots...)
}

// newHarnessWith is newHarness with initializationOptions.
func newHarnessWith(t *testing.T, initOptions any, roots ...string) *harness {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	a, b := net.Pipe()
	srv := New("test", nil)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, a) }()

	rc := &recordingClient{diags: map[string][]protocol.Diagnostic{}, count: map[string]int{}}
	_, conn, dispatcher := protocol.NewClient(ctx, rc, jsonrpc2.NewStream(b))
	t.Cleanup(func() { _ = conn.Close() })

	h := &harness{t: t, ctx: ctx, server: dispatcher, client: rc, done: done}
	dynamic := true
	params := &protocol.InitializeParams{Capabilities: protocol.ClientCapabilities{
		Workspace: &protocol.WorkspaceClientCapabilities{
			DidChangeWatchedFiles: &protocol.DidChangeWatchedFilesClientCapabilities{DynamicRegistration: &dynamic},
			WorkspaceEdit: &protocol.WorkspaceEditClientCapabilities{
				ResourceOperations: []protocol.ResourceOperationKind{protocol.ResourceOperationKindRename},
			},
		},
	}}
	if initOptions != nil {
		raw, err := json.Marshal(initOptions)
		if err != nil {
			t.Fatal(err)
		}
		params.InitializationOptions = raw
	}
	if len(roots) > 0 {
		folders := make([]protocol.WorkspaceFolder, len(roots))
		for i, r := range roots {
			folders[i] = protocol.WorkspaceFolder{URI: fileURI(r), Name: filepath.Base(r)}
		}
		params.WorkspaceFolders = protocol.NewNullable(folders)
	}
	res, err := dispatcher.Initialize(ctx, params)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if res.Capabilities.DefinitionProvider != protocol.Boolean(true) {
		t.Fatalf("definitionProvider = %#v", res.Capabilities.DefinitionProvider)
	}
	if !slices.Contains(res.Capabilities.ExecuteCommandProvider.Commands, CommandBuild) {
		t.Fatalf("executeCommandProvider = %+v", res.Capabilities.ExecuteCommandProvider)
	}
	if res.Capabilities.ReferencesProvider != protocol.Boolean(true) {
		t.Fatalf("referencesProvider = %#v", res.Capabilities.ReferencesProvider)
	}
	if err := dispatcher.Initialized(ctx, &protocol.InitializedParams{}); err != nil {
		t.Fatalf("initialized: %v", err)
	}
	return h
}

func fileURI(path string) lspuri.URI { return lspuri.URI(uri.FromPath(path)) }

func (h *harness) open(path string, version int32, text string) {
	h.t.Helper()
	err := h.server.DidOpen(h.ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{
		URI: fileURI(path), LanguageID: "yaml", Version: version, Text: text,
	}})
	if err != nil {
		h.t.Fatalf("didOpen: %v", err)
	}
}

func (h *harness) change(path string, version int32, text string) {
	h.t.Helper()
	err := h.server.DidChange(h.ctx, &protocol.DidChangeTextDocumentParams{
		TextDocument:   protocol.VersionedTextDocumentIdentifier{URI: fileURI(path), Version: version},
		ContentChanges: []protocol.TextDocumentContentChangeEvent{&protocol.TextDocumentContentChangeWholeDocument{Text: text}},
	})
	if err != nil {
		h.t.Fatalf("didChange: %v", err)
	}
}

// definition returns the target path, or "" for a null result.
func (h *harness) definition(path string, line, char uint32) string {
	h.t.Helper()
	res, err := h.server.Definition(h.ctx, &protocol.DefinitionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
		Position:     protocol.Position{Line: line, Character: char},
	}})
	if err != nil {
		h.t.Fatalf("definition %s:%d:%d: %v", path, line, char, err)
	}
	return locationPath(h.t, res)
}

func locationPath(t *testing.T, res protocol.DefinitionResult) string {
	t.Helper()
	if res == nil {
		return ""
	}
	loc, ok := res.(*protocol.Location)
	if !ok {
		t.Fatalf("result type %T, want *protocol.Location", res)
	}
	if loc == nil {
		return ""
	}
	if loc.Range != (protocol.Range{}) {
		t.Errorf("range = %+v, want start of file", loc.Range)
	}
	p, err := uri.ToPath(string(loc.URI))
	if err != nil {
		t.Fatalf("result uri %q: %v", loc.URI, err)
	}
	return p
}

// fixture returns the absolute path of a file under testdata/fixtures.
func fixture(t *testing.T, rel string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", rel))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// pos returns the zero-based line and the UTF-16 column of the first
// occurrence of needle in the file. Fixture lines used with pos are ASCII up
// to the needle, so byte and UTF-16 columns agree; Unicode is tested with
// hand-computed positions in TestDefinitionUTF16.
func pos(t *testing.T, path, needle string) (uint32, uint32) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(b), "\n") {
		if c := strings.Index(line, needle); c >= 0 {
			return uint32(i), uint32(c)
		}
	}
	t.Fatalf("%q not found in %s", needle, path)
	return 0, 0
}

func TestDefinitionFromDisk(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name, file, needle, want string
	}{
		{"overlay to base dir", "basic/overlays/dev/kustomization.yaml", "../../base", "basic/base/kustomization.yaml"},
		{"file resource", "basic/overlays/dev/kustomization.yaml", "configmap.yaml", "basic/overlays/dev/configmap.yaml"},
		{"base file resource", "basic/base/kustomization.yaml", "service.yaml", "basic/base/service.yaml"},
		{"second overlay, same base, flow+quoted", "basic/overlays/prod/kustomization.yaml", `"../../base"`, "basic/base/kustomization.yaml"},
		{"nested: kustomization.yml", "nested/app/kustomization.yaml", "../base", "nested/base/kustomization.yml"},
		{"nested: Kustomization", "nested/base/kustomization.yml", "../common", "nested/common/Kustomization"},
		{"nested: from Kustomization file", "nested/common/Kustomization", "namespace.yaml", "nested/common/namespace.yaml"},
		{"circular a->b", "circular/a/kustomization.yaml", "../b", "circular/b/kustomization.yaml"},
		{"circular b->a", "circular/b/kustomization.yaml", "../a", "circular/a/kustomization.yaml"},
		{"multidoc first doc", "multidoc/kustomization.yaml", "cm.yaml", "multidoc/cm.yaml"},
		{"patches path", "patches/kustomization.yaml", "increase_replicas.yaml", "patches/increase_replicas.yaml"},
		{"patches path quoted, with target", "patches/kustomization.yaml", `"set_memory.yaml"`, "patches/set_memory.yaml"},
		{"patchesJson6902 path", "patches/kustomization.yaml", "json_patch.yaml", "patches/json_patch.yaml"},
		{"patchesStrategicMerge entry", "patches/kustomization.yaml", "strategic.yaml", "patches/strategic.yaml"},
		{"resources next to patches", "patches/kustomization.yaml", "deployment.yaml", "patches/deployment.yaml"},
		{"bases dir", "fields/app/kustomization.yaml", "../legacy", "fields/legacy/kustomization.yaml"},
		{"components dir", "fields/app/kustomization.yaml", "../components/monitoring", "fields/components/monitoring/kustomization.yaml"},
		{"crds file", "fields/app/kustomization.yaml", "crds/thing.yaml", "fields/app/crds/thing.yaml"},
		{"configurations file", "fields/app/kustomization.yaml", "kustomizeconfig.yaml", "fields/app/kustomizeconfig.yaml"},
		{"generators file", "fields/app/kustomization.yaml", "gen.yaml", "fields/app/gen.yaml"},
		{"transformers file", "fields/app/kustomization.yaml", "labels.yaml", "fields/app/labels.yaml"},
		{"replacements path", "fields/app/kustomization.yaml", "replacement.yaml", "fields/app/replacement.yaml"},
		{"configMapGenerator files", "fields/app/kustomization.yaml", "app.properties", "fields/app/app.properties"},
		{"configMapGenerator key=path", "fields/app/kustomization.yaml", "configs/prod.json", "fields/app/configs/prod.json"},
		{"configMapGenerator envs", "fields/app/kustomization.yaml", "app.env", "fields/app/app.env"},
		{"secretGenerator env", "fields/app/kustomization.yaml", "secret.env", "fields/app/secret.env"},
		{"helmCharts valuesFile", "fields/app/kustomization.yaml", "values.yaml", "fields/app/values.yaml"},
		{"openapi path", "fields/app/kustomization.yaml", "schema.json", "fields/app/schema.json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := fixture(t, c.file)
			line, col := pos(t, file, c.needle)
			for _, dc := range []uint32{0, uint32(len(c.needle)) / 2, uint32(len(c.needle))} {
				if got, want := h.definition(file, line, col+dc), fixture(t, c.want); got != want {
					t.Errorf("char +%d: got %q, want %q", dc, got, want)
				}
			}
		})
	}
}

func TestDefinitionNull(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name, file, needle string
		dc                 int
	}{
		{"missing file", "missing/kustomization.yaml", "does-not-exist.yaml", 0},
		{"dir without kustomization", "missing/kustomization.yaml", "no-kustomization", 0},
		{"https remote", "missing/kustomization.yaml", "https://", 3},
		{"hostless remote", "missing/kustomization.yaml", "github.com/org", 2},
		{"on a key", "basic/overlays/dev/kustomization.yaml", "namePrefix", 0},
		{"on resources key", "basic/overlays/dev/kustomization.yaml", "resources", 2},
		{"before item", "basic/overlays/dev/kustomization.yaml", "- ../../base", 0},
		{"second document", "multidoc/kustomization.yaml", "ignored.yaml", 0},
		{"malformed, never parsed", "malformed/kustomization.yaml", "ok.yaml", 0},
		{"missing patch file", "patches/kustomization.yaml", "missing_patch.yaml", 0},
		{"patch path is a directory", "patches/kustomization.yaml", "patchdir", 0},
		{"path inside inline patch", "patches/kustomization.yaml", "/spec/replicas", 2},
		{"patches path key", "patches/kustomization.yaml", "path: increase", 1},
		{"key part of key=path", "fields/app/kustomization.yaml", "config.json=", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := fixture(t, c.file)
			line, col := pos(t, file, c.needle)
			if got := h.definition(file, line, col+uint32(c.dc)); got != "" {
				t.Errorf("got %q, want null", got)
			}
		})
	}

	t.Run("non-kustomization file", func(t *testing.T) {
		file := fixture(t, "basic/base/deployment.yaml")
		if got := h.definition(file, 0, 0); got != "" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("position past end of file", func(t *testing.T) {
		if got := h.definition(fixture(t, "basic/base/kustomization.yaml"), 999, 0); got != "" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("file does not exist", func(t *testing.T) {
		if got := h.definition(fixture(t, "nope/kustomization.yaml"), 0, 0); got != "" {
			t.Errorf("got %q", got)
		}
	})
}

func TestDefinitionUTF16(t *testing.T) {
	h := newHarness(t)
	// Built at test time rather than committed under testdata: Go module zips
	// reject paths containing characters like 😀, which breaks `go install @latest`.
	dir := filepath.Join(t.TempDir(), "café")
	file := filepath.Join(dir, "kustomization.yaml")
	emoji := filepath.Join(dir, "日本", "😀.yaml")
	e := filepath.Join(dir, "é.yaml")
	if err := os.MkdirAll(filepath.Dir(emoji), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		file: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n" +
			"# 注释: non-ASCII content before the reference\n" +
			"resources: ['é.yaml', 日本/😀.yaml]\n",
		emoji: "",
		e:     "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Line 3: resources: ['é.yaml', 日本/😀.yaml]
	// UTF-16 columns: "resources: [" = 0..11, "'é.yaml'" = 12..19, "," = 20,
	// " " = 21, "日本/😀.yaml" = 22..31 (😀 is a surrogate pair), "]" = 32.
	const line = 3
	cases := map[uint32]string{
		11: "",    // '['
		12: e,     // opening quote
		16: e,     // inside
		20: e,     // just after the closing quote (inclusive end)
		21: "",    // space
		22: emoji, // 日
		25: emoji, // first half of 😀
		26: emoji, // second half of 😀 (mid surrogate pair)
		27: emoji, // '.'
		32: emoji, // just after the token
		33: "",    // past the end of the line content
	}
	for char, want := range cases {
		if got := h.definition(file, line, char); got != want {
			t.Errorf("char %d: got %q, want %q", char, got, want)
		}
	}
}

func TestDefinitionUnsavedBuffer(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	k := filepath.Join(dir, "kustomization.yaml")
	if err := os.WriteFile(k, []byte("resources: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if got := h.definition(k, 1, 5); got != "" {
		t.Fatalf("disk content has no entry, got %q", got)
	}
	h.open(k, 1, "resources:\n  - extra.yaml\n")
	if got := h.definition(k, 1, 5); got != filepath.Join(dir, "extra.yaml") {
		t.Fatalf("buffer entry: got %q", got)
	}

	// A buffer may reference a kustomization that exists only as another
	// unsaved buffer.
	newBase := filepath.Join(dir, "newbase", "kustomization.yaml")
	if err := os.Mkdir(filepath.Dir(newBase), 0o755); err != nil {
		t.Fatal(err)
	}
	h.open(newBase, 1, "resources: []\n")
	h.change(k, 2, "resources:\n  - newbase\n")
	if got := h.definition(k, 1, 5); got != newBase {
		t.Fatalf("unsaved target: got %q", got)
	}

	// After close, disk content applies again.
	if err := h.server.DidClose(h.ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(k)}}); err != nil {
		t.Fatal(err)
	}
	if got := h.definition(k, 1, 5); got != "" {
		t.Fatalf("after close: got %q", got)
	}
}

func TestDefinitionMalformedFallsBackToLastGoodParse(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	k := filepath.Join(dir, "kustomization.yaml")
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	good := "resources:\n  - a.yaml\n"
	h.open(k, 1, good)
	if got := h.definition(k, 1, 4); got != filepath.Join(dir, "a.yaml") {
		t.Fatalf("good parse: got %q", got)
	}

	// The user is typing below the entry; the document no longer parses.
	h.change(k, 2, good+"  bad: [\n")
	if got := h.definition(k, 1, 4); got != filepath.Join(dir, "a.yaml") {
		t.Fatalf("fallback: got %q", got)
	}

	// The entry itself changed: never navigate with stale positions.
	h.change(k, 3, "resources:\n  - b.yaml\n  bad: [\n")
	if got := h.definition(k, 1, 4); got != "" {
		t.Fatalf("stale fallback used: got %q", got)
	}
}

func TestDefinitionSeesPrecedingChange(t *testing.T) {
	// Editors send didChange and then immediately a definition request. The
	// request must observe the change (see transport.go).
	h := newHarness(t)
	dir := t.TempDir()
	names := []string{"x.yaml", "y.yaml"}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k := filepath.Join(dir, "kustomization.yaml")
	h.open(k, 1, "")
	for i := range 200 {
		n := names[i%2]
		h.change(k, int32(i+2), "resources: ["+n+"]\n")
		if got, want := h.definition(k, 0, 13), filepath.Join(dir, n); got != want {
			t.Fatalf("iteration %d: got %q, want %q", i, got, want)
		}
	}
}

func TestStaleChangeIgnored(t *testing.T) {
	// Call the server directly to control ordering exactly: handlers run
	// concurrently in production, so an older version can arrive last.
	s := New("test", nil)
	ctx := t.Context()
	dir := t.TempDir()
	for _, n := range []string{"new.yaml", "old.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k := filepath.Join(dir, "kustomization.yaml")
	change := func(v int32, text string) {
		_ = s.DidChange(ctx, &protocol.DidChangeTextDocumentParams{
			TextDocument:   protocol.VersionedTextDocumentIdentifier{URI: fileURI(k), Version: v},
			ContentChanges: []protocol.TextDocumentContentChangeEvent{&protocol.TextDocumentContentChangeWholeDocument{Text: text}},
		})
	}
	_ = s.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: fileURI(k), Version: 1, Text: ""}})
	change(3, "resources: [new.yaml]\n")
	change(2, "resources: [old.yaml]\n")

	res, err := s.Definition(ctx, &protocol.DefinitionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(k)},
		Position:     protocol.Position{Line: 0, Character: 13},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := locationPath(t, res); got != filepath.Join(dir, "new.yaml") {
		t.Fatalf("got %q, want new.yaml", got)
	}
}

func TestConcurrentChangesAndDefinitions(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	targets := []string{"a.yaml", "b.yaml", "c.yaml"}
	valid := map[string]bool{"": true}
	for _, n := range targets {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		valid[p] = true
	}
	k := filepath.Join(dir, "kustomization.yaml")
	h.open(k, 1, "resources:\n  - a.yaml\n")

	const n = 200
	var wg sync.WaitGroup
	errs := make(chan string, n)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range n {
			text := "resources:\n  - " + targets[i%len(targets)] + "\n"
			if i%7 == 0 {
				text += "  bad: [\n" // interleave malformed buffers
			}
			h.change(k, int32(i+2), text)
		}
	}()
	go func() {
		defer wg.Done()
		for range n {
			if got := h.definition(k, 1, 5); !valid[got] {
				errs <- got
			}
		}
	}()
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Errorf("unexpected target %q", got)
	}

	// Eventually the server reflects the highest version: (n-1)%3 -> a.yaml.
	want := filepath.Join(dir, targets[(n-1)%len(targets)])
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := h.definition(k, 1, 5)
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("final definition = %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShutdownExit(t *testing.T) {
	h := newHarness(t)
	if err := h.server.Shutdown(h.ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if err := h.server.Exit(h.ctx); err != nil {
		t.Fatalf("exit: %v", err)
	}
	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after exit")
	}
}

// references returns each result as "relative/path:line:startChar-endChar".
func (h *harness) references(root, path string, line, char uint32) []string {
	h.t.Helper()
	locs, err := h.server.References(h.ctx, &protocol.ReferenceParams{
		TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
			Position:     protocol.Position{Line: line, Character: char},
		},
		Context: protocol.ReferenceContext{IncludeDeclaration: true},
	})
	if err != nil {
		h.t.Fatalf("references: %v", err)
	}
	out := make([]string, 0, len(locs))
	for _, l := range locs {
		p, err := uri.ToPath(string(l.URI))
		if err != nil {
			h.t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		if l.Range.Start.Line != l.Range.End.Line {
			h.t.Errorf("multi-line range %+v", l.Range)
		}
		out = append(out, fmt.Sprintf("%s:%d:%d-%d", filepath.ToSlash(rel), l.Range.Start.Line, l.Range.Start.Character, l.Range.End.Character))
	}
	return out
}

func TestReferences(t *testing.T) {
	root := fixture(t, "")
	h := newHarness(t, root)
	base := fixture(t, "basic/base/kustomization.yaml")

	cases := []struct {
		name, file, needle string
		want               []string
	}{
		{
			// Cursor not on an entry: who references this kustomization?
			name: "base kustomization from its apiVersion line", file: "basic/base/kustomization.yaml", needle: "apiVersion",
			want: []string{
				"basic/overlays/dev/kustomization.yaml:4:4-14",
				"basic/overlays/prod/kustomization.yaml:3:12-24", // quoted token, quotes included
			},
		},
		{
			name: "file entry", file: "basic/base/kustomization.yaml", needle: "deployment.yaml",
			want: []string{"basic/base/kustomization.yaml:3:4-19"},
		},
		{
			name: "directory entry resolves to the base", file: "basic/overlays/dev/kustomization.yaml", needle: "../../base",
			want: []string{
				"basic/overlays/dev/kustomization.yaml:4:4-14",
				"basic/overlays/prod/kustomization.yaml:3:12-24",
			},
		},
		{
			name: "patch path", file: "patches/kustomization.yaml", needle: "increase_replicas.yaml",
			want: []string{"patches/kustomization.yaml:5:10-32"},
		},
		{
			name: "circular", file: "circular/a/kustomization.yaml", needle: "kind",
			want: []string{"circular/b/kustomization.yaml:3:4-8"},
		},
		{
			name: "nested Kustomization file", file: "nested/common/Kustomization", needle: "kind",
			want: []string{"nested/base/kustomization.yml:3:4-13"},
		},
		{name: "unresolvable entry", file: "missing/kustomization.yaml", needle: "does-not-exist.yaml", want: []string{}},
		{name: "unreferenced kustomization", file: "basic/overlays/dev/kustomization.yaml", needle: "namePrefix", want: []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := fixture(t, c.file)
			line, col := pos(t, file, c.needle)
			got := h.references(root, file, line, col+1)
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v\nwant %v", got, c.want)
			}
		})
	}

	t.Run("plain resource file: which kustomizations include it", func(t *testing.T) {
		got := h.references(root, fixture(t, "basic/base/deployment.yaml"), 0, 0)
		if want := []string{"basic/base/kustomization.yaml:3:4-19"}; !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
		if got := h.references(root, fixture(t, "patches/set_memory.yaml"), 0, 0); !slices.Equal(got, []string{"patches/kustomization.yaml:6:10-27"}) {
			t.Errorf("patch file: got %v", got)
		}
		if got := h.references(root, fixture(t, "basic/overlays/dev/kustomization.yaml"), 0, 0); len(got) != 0 {
			t.Errorf("unreferenced: got %v", got)
		}
	})

	t.Run("unsaved buffer adds a reference", func(t *testing.T) {
		prod := fixture(t, "basic/overlays/prod/kustomization.yaml")
		h.open(prod, 1, "resources:\n  - ../../base\n  - ../../base/service.yaml\n")
		line, col := pos(t, base, "service.yaml")
		got := h.references(root, base, line, col)
		want := []string{"basic/base/kustomization.yaml:4:4-16", "basic/overlays/prod/kustomization.yaml:2:4-27"}
		if !slices.Equal(got, want) {
			t.Errorf("got %v\nwant %v", got, want)
		}
	})
}

func TestReferencesWithoutWorkspaceFolders(t *testing.T) {
	// No workspace folders: the server falls back to the nearest .git root.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, c := range map[string]string{
		"base/kustomization.yaml":       "resources: []\n",
		"overlays/a/kustomization.yaml": "resources: [../../base]\n",
		"deep/x/y/z/kustomization.yaml": "resources: [../../../../base]\n",
	} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := newHarness(t)
	got := h.references(dir, filepath.Join(dir, "base", "kustomization.yaml"), 0, 0)
	want := []string{"deep/x/y/z/kustomization.yaml:0:12-28", "overlays/a/kustomization.yaml:0:12-22"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func diagSummary(d []protocol.Diagnostic) []string {
	out := make([]string, len(d))
	for i, x := range d {
		code, _ := x.Code.(protocol.String)
		out[i] = fmt.Sprintf("%d:%d-%d %s", x.Range.Start.Line, x.Range.Start.Character, x.Range.End.Character, code)
	}
	return out
}

func TestDiagnostics(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	k := filepath.Join(dir, "kustomization.yaml")
	if err := os.WriteFile(filepath.Join(dir, "ok.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Problems are reported with exact UTF-16 ranges.
	h.open(k, 1, "resources:\n  - ok.yaml\n  - 日本.yaml\n")
	got := h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	if s := diagSummary(got); s[0] != "2:4-11 not-found" {
		t.Fatalf("got %v", s)
	}
	if got[0].Severity != protocol.DiagnosticSeverityError {
		t.Errorf("severity %v", got[0].Severity)
	}

	// Fixing the buffer clears them.
	h.change(k, 2, "resources:\n  - ok.yaml\n")
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 0 })

	// Malformed YAML is reported on its line.
	h.change(k, 3, "resources:\n  - ok.yaml\n bad: [\n")
	got = h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	if code, _ := got[0].Code.(protocol.String); code != "yaml-syntax" {
		t.Fatalf("got %v", diagSummary(got))
	}

	// Opening another buffer that creates the missing file fixes this one.
	h.change(k, 4, "resources:\n  - new.yaml\n")
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	h.open(filepath.Join(dir, "new.yaml"), 1, "")
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 0 })

	// Closing clears diagnostics.
	h.change(k, 5, "resources: [gone.yaml]\n")
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	if err := h.server.DidClose(h.ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(k)}}); err != nil {
		t.Fatal(err)
	}
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 0 })
}

func TestDiagnosticsCycleAndNonKustomization(t *testing.T) {
	h := newHarness(t)
	a := fixture(t, "circular/a/kustomization.yaml")
	b, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	h.open(a, 1, string(b))
	got := h.waitDiagnostics(a, func(d []protocol.Diagnostic) bool { return len(d) == 1 })
	msg, _ := got[0].Message.(protocol.String)
	if !strings.Contains(string(msg), "circular reference: . → ../b → .") {
		t.Errorf("message %q", msg)
	}

	// Plain YAML files get no diagnostics at all.
	dep := fixture(t, "basic/base/deployment.yaml")
	h.open(dep, 1, "this: [is not checked\n")
	time.Sleep(3 * diagnosticsDelay)
	h.client.mu.Lock()
	n := h.client.count[dep]
	h.client.mu.Unlock()
	if n != 0 {
		t.Errorf("published %d times for a non-kustomization file", n)
	}
}

func TestDiagnosticsNotRepublishedWhenUnchanged(t *testing.T) {
	h := newHarness(t)
	k := fixture(t, "missing/kustomization.yaml")
	b, _ := os.ReadFile(k)
	h.open(k, 1, string(b))
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 2 }) // missing file + dir without kustomization
	other := filepath.Join(t.TempDir(), "x.yaml")
	for i := range 5 {
		h.change(other, int32(i+1), "a: b\n") // unrelated edits trigger checks
		time.Sleep(2 * diagnosticsDelay)
	}
	h.client.mu.Lock()
	n := h.client.count[k]
	h.client.mu.Unlock()
	if n != 1 {
		t.Errorf("published %d times, want 1", n)
	}
}

func (h *harness) build(arg any) (string, error) {
	h.t.Helper()
	raw, err := json.Marshal(arg)
	if err != nil {
		h.t.Fatal(err)
	}
	res, err := h.server.ExecuteCommand(h.ctx, &protocol.ExecuteCommandParams{
		Command:   CommandBuild,
		Arguments: []protocol.LSPAny{raw},
	})
	if err != nil {
		return "", err
	}
	var out string
	if err := json.Unmarshal(res, &out); err != nil {
		h.t.Fatalf("result %s: %v", res, err)
	}
	return out, nil
}

func TestExecuteCommandBuild(t *testing.T) {
	h := newHarness(t)
	k := fixture(t, "basic/overlays/dev/kustomization.yaml")

	out, err := h.build(string(fileURI(k)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "name: dev-app") {
		t.Errorf("output:\n%s", out)
	}

	// Unsaved buffer content is rendered.
	h.open(k, 1, "resources: [../../base]\nnamePrefix: edited-\n")
	if out, err = h.build(string(fileURI(k))); err != nil || !strings.Contains(out, "name: edited-app") {
		t.Errorf("unsaved: %v\n%s", err, out)
	}

	// Errors come back as JSON-RPC errors, not crashes.
	if _, err := h.build(string(fileURI(fixture(t, "missing/kustomization.yaml")))); err == nil || !strings.Contains(err.Error(), "remote references cannot be rendered offline") && !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing: err = %v", err)
	}
	if _, err := h.build(42); err == nil {
		t.Error("non-string argument accepted")
	}
	if _, err := h.server.ExecuteCommand(h.ctx, &protocol.ExecuteCommandParams{Command: "nope"}); err == nil {
		t.Error("unknown command accepted")
	}
}

func TestWatchedFilesRefreshDiagnostics(t *testing.T) {
	h := newHarness(t)

	// The server registers file watching after initialized.
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.client.mu.Lock()
		regs := append([]protocol.Registration(nil), h.client.regs...)
		h.client.mu.Unlock()
		if len(regs) == 1 {
			if regs[0].Method != protocol.MethodWorkspaceDidChangeWatchedFiles || !json.Valid(regs[0].RegisterOptions) {
				t.Fatalf("registration = %+v", regs[0])
			}
			if !strings.Contains(string(regs[0].RegisterOptions), `"globPattern":"**/*.{yaml,yml,json}","kind":2`) {
				t.Fatalf("missing schema change watcher: %s", regs[0].RegisterOptions)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no registration; got %+v", regs)
		}
		time.Sleep(10 * time.Millisecond)
	}

	dir := t.TempDir()
	k := filepath.Join(dir, "kustomization.yaml")
	h.open(k, 1, "resources: [later.yaml]\n")
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 1 })

	// The file appears on disk outside the editor; the client reports it.
	later := filepath.Join(dir, "later.yaml")
	if err := os.WriteFile(later, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := h.server.DidChangeWatchedFiles(h.ctx, &protocol.DidChangeWatchedFilesParams{
		Changes: []protocol.FileEvent{{URI: fileURI(later), Type: protocol.FileChangeTypeCreated}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitDiagnostics(k, func(d []protocol.Diagnostic) bool { return len(d) == 0 })
}

func (h *harness) hover(path string, line, char uint32) string {
	h.t.Helper()
	res, err := h.server.Hover(h.ctx, &protocol.HoverParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(path)},
		Position:     protocol.Position{Line: line, Character: char},
	}})
	if err != nil {
		h.t.Fatalf("hover: %v", err)
	}
	if res == nil {
		return ""
	}
	mc, ok := res.Contents.(*protocol.MarkupContent)
	if !ok || mc.Kind != protocol.MarkupKindMarkdown {
		h.t.Fatalf("contents %#v", res.Contents)
	}
	return mc.Value
}

func TestHover(t *testing.T) {
	h := newHarness(t, fixture(t, ""))
	cases := []struct {
		name, file, needle string
		want               []string // substrings; empty means no hover
	}{
		{"dir entry", "basic/overlays/dev/kustomization.yaml", "../../base", []string{"**resources** `../../base`", "→ kustomization `../../base/kustomization.yaml`"}},
		{"file entry", "basic/overlays/dev/kustomization.yaml", "configmap.yaml", []string{"→ file `configmap.yaml`"}},
		{"patch path", "patches/kustomization.yaml", "set_memory", []string{"**patches**", "→ file `set_memory.yaml`"}},
		{"missing", "missing/kustomization.yaml", "does-not-exist", []string{"Not found"}},
		{"no kustomization", "missing/kustomization.yaml", "no-kustomization", []string{"without a kustomization"}},
		{"remote", "missing/kustomization.yaml", "https://", []string{"Remote reference"}},
		{"patch is dir", "patches/kustomization.yaml", "patchdir", []string{"needs a file"}},
		{"referenced by", "basic/base/kustomization.yaml", "kind", []string{"**Referenced by 2 kustomization entries**", "`../overlays/dev/kustomization.yaml` (resources)", "`../overlays/prod/kustomization.yaml`"}},
		{"unreferenced", "basic/overlays/dev/kustomization.yaml", "namePrefix", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := fixture(t, c.file)
			line, col := pos(t, file, c.needle)
			got := h.hover(file, line, col+1)
			if len(c.want) == 0 && got != "" {
				t.Errorf("unexpected hover %q", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("hover %q lacks %q", got, w)
				}
			}
		})
	}
	// A plain resource file shows which kustomizations include it.
	if got := h.hover(fixture(t, "basic/base/deployment.yaml"), 0, 0); !strings.Contains(got, "**Referenced by 1 kustomization entry**") || !strings.Contains(got, "`kustomization.yaml` (resources)") {
		t.Errorf("resource file hover %q", got)
	}
	if got := h.hover(fixture(t, "missing/no-kustomization/deployment.yaml"), 0, 0); got != "" {
		t.Errorf("unreferenced file hover %q", got)
	}
}

func TestDocumentLink(t *testing.T) {
	h := newHarness(t)
	file := fixture(t, "missing/kustomization.yaml")
	links, err := h.server.DocumentLink(h.ctx, &protocol.DocumentLinkParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(file)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Errorf("unresolvable entries got links: %+v", links)
	}

	file = fixture(t, "basic/overlays/dev/kustomization.yaml")
	links, err = h.server.DocumentLink(h.ctx, &protocol.DocumentLinkParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(file)}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range links {
		p, _ := uri.ToPath(string(*l.Target))
		got = append(got, fmt.Sprintf("%d:%d-%d %s", l.Range.Start.Line, l.Range.Start.Character, l.Range.End.Character, filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p)))
	}
	want := []string{"4:4-14 base/kustomization.yaml", "5:4-18 dev/configmap.yaml"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	for _, p := range []string{"app/deploy.yaml", "app/data.json", "base/kustomization.yaml"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k := filepath.Join(dir, "app", "kustomization.yaml")

	complete := func(text string, line, char uint32) []string {
		t.Helper()
		h.open(k, 1, text)
		res, err := h.server.Completion(h.ctx, &protocol.CompletionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(k)},
			Position:     protocol.Position{Line: line, Character: char},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if res == nil {
			return nil
		}
		items, ok := res.(protocol.CompletionItemSlice)
		if !ok {
			t.Fatalf("result %T", res)
		}
		var out []string
		for _, it := range items {
			te := it.TextEdit.(*protocol.TextEdit)
			out = append(out, fmt.Sprintf("%s@%d-%d", te.NewText, te.Range.Start.Character, te.Range.End.Character))
		}
		return out
	}

	if got, want := complete("resources:\n  - d\n", 1, 5), []string{"data.json@4-5", "deploy.yaml@4-5"}; !slices.Equal(got, want) {
		t.Errorf("file prefix: got %v, want %v", got, want)
	}
	if got, want := complete("resources:\n  - ../\n", 1, 7), []string{"app/@7-7", "base/@7-7"}; !slices.Equal(got, want) {
		t.Errorf("parent dir: got %v, want %v", got, want)
	}
	// UTF-16: a non-ASCII character earlier on the line shifts byte offsets.
	// UTF-16: "      - é=de" — é is 2 bytes but 1 UTF-16 unit, so the
	// path starts at character 10 (byte 11) and the cursor is at 12.
	if got, want := complete("configMapGenerator:\n  - name: c\n    files:\n      - é=de\n", 3, 12), []string{"deploy.yaml@10-12"}; !slices.Equal(got, want) {
		t.Errorf("key=path with non-ASCII key: got %v, want %v", got, want)
	}
	if got, want := complete("patches:\n  - path: de\n", 1, 12), []string{"deploy.yaml@10-12"}; !slices.Equal(got, want) {
		t.Errorf("patch path: got %v, want %v", got, want)
	}
	if got, want := complete("patches:\n  - pa\n", 1, 6), []string{"path: @4-6"}; !slices.Equal(got, want) {
		t.Errorf("patch path key: got %v, want %v", got, want)
	}
	if got, want := complete("configMapGenerator:\n  - name: c\n    fi\n", 2, 6), []string{"files:\n      - @4-6"}; !slices.Equal(got, want) {
		t.Errorf("generator files key: got %q, want %q", got, want)
	}
	if got, want := complete("openapi:\n  pa\n", 1, 4), []string{"path: @2-4"}; !slices.Equal(got, want) {
		t.Errorf("openapi path key: got %v, want %v", got, want)
	}
	if got, want := complete("helmGlobals:\n  chartHome: ../\n", 1, 16), []string{"app/@16-16", "base/@16-16"}; !slices.Equal(got, want) {
		t.Errorf("helmGlobals dirs only: got %v, want %v", got, want)
	}
	if got := complete("namePrefix: d\n", 0, 13); got != nil {
		t.Errorf("non-path field: got %v", got)
	}
}

func TestPatchCompletion(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	write := func(p, content string) string {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	write("base/kustomization.yaml", "resources: [deployment.yaml]\n")
	write("base/deployment.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  replicas: 1\n  template:\n    spec:\n      containers:\n        - name: app\n")
	write("app/kustomization.yaml", "resources: [../base]\npatches:\n  - path: patch.yaml\n    target:\n      kind: Deployment\n      name: web\n")
	p := write("app/patch.yaml", "")

	complete := func(text string, line, char uint32) []string {
		t.Helper()
		h.open(p, 1, text)
		res, err := h.server.Completion(h.ctx, &protocol.CompletionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
			TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(p)},
			Position:     protocol.Position{Line: line, Character: char},
		}})
		if err != nil {
			t.Fatal(err)
		}
		items, _ := res.(protocol.CompletionItemSlice)
		var out []string
		for _, it := range items {
			te := it.TextEdit.(*protocol.TextEdit)
			out = append(out, fmt.Sprintf("%s@%d-%d", te.NewText, te.Range.Start.Character, te.Range.End.Character))
		}
		return out
	}

	if got, want := complete("- op: replace\n  pa\n", 1, 4), []string{"path: @2-4", "value: @2-4", "from: @2-4"}; !slices.Equal(got, want) {
		t.Errorf("keys: got %v, want %v", got, want)
	}
	if got := complete("- op: r\n", 0, 7); len(got) != 6 || got[2] != "replace@6-7" {
		t.Errorf("ops: got %v", got)
	}
	if got, want := complete("- op: replace\n  path: \n", 1, 8), []string{"/apiVersion@8-8", "/kind@8-8", "/metadata@8-8", "/spec@8-8"}; !slices.Equal(got, want) {
		t.Errorf("root pointer: got %v, want %v", got, want)
	}
	if got, want := complete("- op: replace\n  path: /spec/re\n", 1, 16), []string{"replicas@14-16", "template@14-16"}; !slices.Equal(got, want) {
		t.Errorf("nested pointer: got %v, want %v", got, want)
	}
	if got, want := complete("- op: add\n  path: /spec/template/spec/containers/\n", 1, 39), []string{"0@39-39", "-@39-39"}; !slices.Equal(got, want) {
		t.Errorf("list pointer: got %v, want %v", got, want)
	}
	// A YAML file that is neither referenced as a patch nor looks like one.
	other := write("app/deployment.yaml", "")
	h.open(other, 1, "kind: Deployment\nmet\n")
	res, _ := h.server.Completion(h.ctx, &protocol.CompletionParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(other)},
		Position:     protocol.Position{Line: 1, Character: 3},
	}})
	if res != nil {
		t.Errorf("plain resource: got %v", res)
	}
}

func TestRename(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	write := func(p, content string) string {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	k := write("app/kustomization.yaml", "resources:\n  - deployment.yaml\n  - \"service.yaml\"\n")
	write("app/service.yaml", "kind: Service\n")
	write("app/deployment.yaml", "kind: Deployment\n")
	write("overlay/kustomization.yaml", "resources:\n  - ../app/service.yaml\n")
	h.open(k, 3, "resources:\n  - deployment.yaml\n  - \"service.yaml\"\n")
	pos := protocol.TextDocumentPositionParams{TextDocument: protocol.TextDocumentIdentifier{URI: fileURI(k)}, Position: protocol.Position{Line: 2, Character: 8}}

	prep, err := h.server.PrepareRename(h.ctx, &protocol.PrepareRenameParams{TextDocumentPositionParams: pos})
	if err != nil {
		t.Fatal(err)
	}
	ph, ok := prep.(*protocol.PrepareRenamePlaceholder)
	if !ok || ph.Placeholder != "service.yaml" || ph.Range.Start.Character != 5 || ph.Range.End.Character != 17 {
		t.Fatalf("prepare = %#v", prep)
	}

	edit, err := h.server.Rename(h.ctx, &protocol.RenameParams{TextDocumentPositionParams: pos, NewName: "svc.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range edit.DocumentChanges {
		switch c := c.(type) {
		case *protocol.TextDocumentEdit:
			v := "null"
			if c.TextDocument.Version != nil {
				v = fmt.Sprint(*c.TextDocument.Version)
			}
			for _, e := range c.Edits {
				te := e.(*protocol.TextEdit)
				got = append(got, fmt.Sprintf("edit %s@%s %d:%d-%d %s", filepath.Base(filepath.Dir(string(c.TextDocument.URI))), v, te.Range.Start.Line, te.Range.Start.Character, te.Range.End.Character, te.NewText))
			}
		case *protocol.RenameFile:
			got = append(got, fmt.Sprintf("rename %s -> %s", filepath.Base(string(c.OldURI)), filepath.Base(string(c.NewURI))))
		}
	}
	want := []string{
		`edit app@3 2:4-18 "svc.yaml"`,
		`edit overlay@null 1:4-23 ../app/svc.yaml`,
		`rename service.yaml -> svc.yaml`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Not on an entry: nothing to rename. Errors carry a reason.
	pos.Position = protocol.Position{Line: 0, Character: 2}
	if prep, err := h.server.PrepareRename(h.ctx, &protocol.PrepareRenameParams{TextDocumentPositionParams: pos}); prep != nil || err != nil {
		t.Errorf("off entry: %v, %v", prep, err)
	}
	pos.Position = protocol.Position{Line: 1, Character: 6}
	if _, err := h.server.Rename(h.ctx, &protocol.RenameParams{TextDocumentPositionParams: pos, NewName: "service.yaml"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing target: %v", err)
	}
}

func TestWillRenameFiles(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	write := func(p, content string) string {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	write("base/kustomization.yaml", "resources:\n  - deployment.yaml\n")
	write("base/deployment.yaml", "kind: Deployment\n")
	write("dev/kustomization.yaml", "resources:\n  - ../base\n  - ../base/deployment.yaml\n")
	write("prod/kustomization.yaml", "resources:\n  - '../base'\n")

	edit, err := h.server.WillRenameFiles(h.ctx, &protocol.RenameFilesParams{Files: []protocol.FileRename{
		{OldURI: string(fileURI(filepath.Join(dir, "base"))), NewURI: string(fileURI(filepath.Join(dir, "core")))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range edit.DocumentChanges {
		tde, ok := c.(*protocol.TextDocumentEdit)
		if !ok {
			t.Fatalf("unexpected change %T (the client performs the move)", c)
		}
		for _, e := range tde.Edits {
			te := e.(*protocol.TextEdit)
			got = append(got, fmt.Sprintf("%s %d:%d %s", filepath.Base(filepath.Dir(string(tde.TextDocument.URI))), te.Range.Start.Line, te.Range.Start.Character, te.NewText))
		}
	}
	want := []string{"dev 1:4 ../core", "dev 2:4 ../core/deployment.yaml", "prod 1:4 '../core'"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Unreferenced files: no edit.
	edit, err = h.server.WillRenameFiles(h.ctx, &protocol.RenameFilesParams{Files: []protocol.FileRename{
		{OldURI: string(fileURI(filepath.Join(dir, "README.md"))), NewURI: string(fileURI(filepath.Join(dir, "R.md")))},
	}})
	if err != nil || edit != nil {
		t.Errorf("unreferenced: %v, %v", edit, err)
	}
}

func TestFluxWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(fixture(t, "flux"))); err != nil {
		t.Fatal(err)
	}
	flux := filepath.Join(root, "clusters/prod/apps.yaml")
	h := newHarness(t, root)
	line, col := pos(t, flux, "./apps/prod")
	if hover := h.hover(flux, line, col); !strings.Contains(hover, "no enclosing Git") {
		t.Fatal(hover)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	for token, target := range map[string]string{"./apps/prod": "apps/prod/kustomization.yaml", "../base": "apps/base/kustomization.yaml", "/infra": "infra"} {
		l, c := pos(t, flux, token)
		if got := h.definition(flux, l, c); got != filepath.Join(root, target) {
			t.Errorf("%s definition = %s", token, got)
		}
	}
	for _, target := range []string{"apps/prod/kustomization.yaml", "infra/cm.yaml"} {
		refs := h.references(root, filepath.Join(root, target), 0, 0)
		if len(refs) != 1 || !strings.HasPrefix(refs[0], "clusters/prod/apps.yaml:") {
			t.Errorf("%s references = %v", target, refs)
		}
	}
	id := protocol.TextDocumentIdentifier{URI: fileURI(flux)}
	links, err := h.server.DocumentLink(h.ctx, &protocol.DocumentLinkParams{TextDocument: id})
	if err != nil || len(links) != 3 {
		t.Fatalf("links %v, %v", links, err)
	}
	edit, err := h.server.Rename(h.ctx, &protocol.RenameParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{TextDocument: id, Position: protocol.Position{Line: line, Character: col}}, NewName: "apps/live"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(edit)
	if !strings.Contains(string(data), `"newText":"./apps/live"`) {
		t.Fatalf("rename %s", data)
	}
	content, err := os.ReadFile(flux)
	if err != nil {
		t.Fatal(err)
	}
	h.open(flux, 1, strings.Replace(string(content), "/infra", "/missing", 1))
	h.waitDiagnostics(flux, func(ds []protocol.Diagnostic) bool {
		return len(ds) == 1 && ds[0].Severity == protocol.DiagnosticSeverityWarning
	})
}

// blockingRWC models os.Stdin on an idle terminal: Read blocks forever and
// Close does not unblock it.
type blockingRWC struct {
	block   chan struct{}
	entered chan struct{} // receives once per Read call
}

func (b blockingRWC) Read([]byte) (int, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.block
	return 0, io.EOF
}
func (blockingRWC) Write(p []byte) (int, error) { return len(p), nil }
func (blockingRWC) Close() error                { return nil }

// Cancelling the context (SIGINT/SIGTERM) must stop Serve even when the
// transport's Read cannot be interrupted. Regression test for issue #4.
func TestServeReturnsOnCancelWithBlockedRead(t *testing.T) {
	rwc := blockingRWC{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	t.Cleanup(func() { close(rwc.block) })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- New("test", nil).Serve(ctx, rwc) }()
	select {
	case <-rwc.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("read loop never called Read")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after context cancellation")
	}
}
