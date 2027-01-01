package lsp

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"go.lsp.dev/protocol"
	lspuri "go.lsp.dev/uri"

	"github.com/xiantang/kustomize-ls/internal/kustomize"
)

func TestBuildCancellationPrecedesResult(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("build superseded")
	ch := make(chan buildResult, 1)
	cancel(cause)
	if out, err := awaitBuild(ctx, ch); out != nil || err != cause {
		t.Fatalf("pending render: got %q, %v; want cancellation cause", out, err)
	}

	// If the result case wins the select, neither output nor a renderer
	// error should override the caller's cancellation cause.
	for _, r := range []buildResult{{out: []byte("kind: ConfigMap\n")}, {err: context.Canceled}} {
		if out, err := r.response(ctx); out != nil || err != cause {
			t.Fatalf("completed render %+v: got %q, %v; want cancellation cause", r, out, err)
		}
	}
}

func TestRelPreservesAbsolutePathWithoutAbsoluteBase(t *testing.T) {
	path := fixture(t, "crd/crds/widget.yaml")
	if got := rel("app", path); got != path {
		t.Fatalf("rel = %q, want original %q", got, path)
	}
}

// Cancel the underlying context at a synchronous cancellation check. Done,
// Err and Cause all reflect the same cancellation.
type cancelOnCheck struct {
	context.Context
	cancel context.CancelFunc
	at     int64
	checks atomic.Int64
}

func (c *cancelOnCheck) Err() error {
	if c.checks.Add(1) == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCRDCancellationDiscardsPartialResults(t *testing.T) {
	root := fixture(t, "crd")
	path := filepath.Join(root, "app/widget.yaml")
	const header = "apiVersion: example.com/v1\nkind: Widget\nspec:\n  "
	completion := func(tail string) func(*Server, context.Context) []string {
		text := []byte(header + tail)
		return func(s *Server, ctx context.Context) []string {
			result := s.crdCompletion(ctx, path, text, len(text))
			if result == nil {
				return nil
			}
			labels := []string{}
			for _, item := range result.(protocol.CompletionItemSlice) {
				labels = append(labels, item.Label)
			}
			return labels
		}
	}
	pointers := func(s *Server, ctx context.Context) []string {
		sel := []*kustomize.Selector{{Group: "example.com", Version: "v1", Kind: "Widget"}}
		children := s.crdPointerChildren(ctx, path, sel, "/spec")
		if children == nil {
			return nil
		}
		labels := []string{}
		for _, child := range children {
			labels = append(labels, child.Segment)
		}
		return labels
	}
	keys := []string{"size", "color", "enabled", "ports", "selector", "extra"}
	for _, tc := range []struct {
		name string
		run  func(*Server, context.Context) []string
		want []string
	}{
		{"keys", completion(""), keys},
		{"enum", completion("color: b"), []string{"red", "blue"}},
		{"pointers", pointers, keys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Measure a complete cold lookup, then interrupt an identical
			// lookup at every check, including after items have accumulated.
			run := func(at int64) ([]string, *cancelOnCheck) {
				s := New("test", nil)
				s.roots = []string{root}
				parent, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				ctx := &cancelOnCheck{Context: parent, cancel: cancel, at: at}
				return tc.run(s, ctx), ctx
			}
			got, baseline := run(0)
			if !slices.Equal(got, tc.want) || baseline.checks.Load() < int64(len(tc.want)) {
				t.Fatalf("uninterrupted: got %v after %d checks, want %v", got, baseline.checks.Load(), tc.want)
			}
			for i := int64(1); i <= baseline.checks.Load(); i++ {
				got, ctx := run(i)
				if context.Cause(ctx) != context.Canceled || got != nil {
					t.Fatalf("check %d: cause %v, results %#v", i, context.Cause(ctx), got)
				}
			}
		})
	}
}

func TestLocationsDiscardPartialReferences(t *testing.T) {
	s := New("test", nil)
	root := t.TempDir()
	target := filepath.Join(root, "shared.yaml")
	s.store.Open(target, 1, []byte("kind: ConfigMap\n"))
	for _, dir := range []string{"a", "b"} {
		s.store.Open(filepath.Join(root, dir, "kustomization.yaml"), 1, []byte("resources: [../shared.yaml]\n"))
	}
	refs := s.workspaceIndex().ReferencesContext(t.Context(), []string{root}, target, s.store)
	if got := s.locations(t.Context(), refs); len(got) != 2 {
		t.Fatalf("expected both references, got %v", got)
	}
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &cancelOnCheck{Context: parent, cancel: cancel, at: 2}
	if got := s.locations(ctx, refs); got != nil || parent.Err() != context.Canceled {
		t.Fatalf("interrupted locations: %#v, cause %v", got, parent.Err())
	}
}

type closingDiagnosticsClient struct {
	protocol.Client
	publish func(*protocol.PublishDiagnosticsParams)
}

func (c closingDiagnosticsClient) PublishDiagnostics(_ context.Context, p *protocol.PublishDiagnosticsParams) error {
	c.publish(p)
	return nil
}

func TestDiagnosticsCloseDuringPublication(t *testing.T) {
	s := New("test", nil)
	root := t.TempDir()
	first := filepath.Join(root, "a/kustomization.yaml")
	last := filepath.Join(root, "b/kustomization.yaml")
	bad := []byte("resources: [missing.yaml]\n")
	published := make(map[lspuri.URI]string)
	var sent []*protocol.PublishDiagnosticsParams
	client := closingDiagnosticsClient{publish: func(p *protocol.PublishDiagnosticsParams) {
		sent = append(sent, p)
		if p.URI == fileURI(first) {
			s.store.Close(last)
		}
	}}
	s.store.Open(last, 1, bad)
	s.publishDiagnostics(t.Context(), client, published)
	s.store.Open(first, 1, bad)
	s.publishDiagnostics(t.Context(), client, published)
	if len(sent) != 3 || sent[0].URI != fileURI(last) || len(sent[0].Diagnostics) != 1 ||
		sent[1].URI != fileURI(first) || len(sent[1].Diagnostics) != 1 ||
		sent[2].URI != fileURI(last) || sent[2].Diagnostics == nil || len(sent[2].Diagnostics) != 0 ||
		len(published) != 1 || published[fileURI(first)] == "" {
		t.Fatalf("expected two reports and one clear for the closed buffer: %+v, published %v", sent, published)
	}
	s.publishDiagnostics(t.Context(), client, published)
	if len(sent) != 3 || len(published) != 1 || published[fileURI(first)] == "" {
		t.Fatalf("third pass should leave diagnostics unchanged: %+v, published %v", sent, published)
	}
}
