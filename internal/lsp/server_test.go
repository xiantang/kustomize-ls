package lsp

import (
	"context"
	"fmt"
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
	done   chan error
}

func newHarness(t *testing.T, roots ...string) *harness {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	a, b := net.Pipe()
	srv := New("test", nil)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, a) }()

	_, conn, dispatcher := protocol.NewClient(ctx, protocol.UnimplementedClient{}, jsonrpc2.NewStream(b))
	t.Cleanup(func() { _ = conn.Close() })

	h := &harness{t: t, ctx: ctx, server: dispatcher, done: done}
	params := &protocol.InitializeParams{}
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
	file := fixture(t, "unicode/café/kustomization.yaml")
	// Line 3: resources: ['é.yaml', 日本/😀.yaml]
	// UTF-16 columns: "resources: [" = 0..11, "'é.yaml'" = 12..19, "," = 20,
	// " " = 21, "日本/😀.yaml" = 22..31 (😀 is a surrogate pair), "]" = 32.
	const line = 3
	emoji := fixture(t, "unicode/café/日本/😀.yaml")
	e := fixture(t, "unicode/café/é.yaml")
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

	t.Run("non-kustomization file", func(t *testing.T) {
		if got := h.references(root, fixture(t, "basic/base/deployment.yaml"), 0, 0); len(got) != 0 {
			t.Errorf("got %v", got)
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
