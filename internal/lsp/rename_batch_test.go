package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.lsp.dev/protocol"
)

func TestWillRenameFilesBatch(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"dev", "base"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, "dev", "kustomization.yaml")
	if err := os.WriteFile(path, []byte("resources: [../base]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, root)
	move := func(from, to string) protocol.FileRename {
		return protocol.FileRename{
			OldURI: string(fileURI(filepath.Join(root, from))),
			NewURI: string(fileURI(filepath.Join(root, to))),
		}
	}
	for _, tc := range []struct {
		name  string
		files []protocol.FileRename
		want  string
	}{
		{"both endpoints move", []protocol.FileRename{move("dev", "overlays/dev"), move("base", "core")}, "../../core"},
		{"swap", []protocol.FileRename{move("dev", "base"), move("base", "dev")}, "../dev"},
		{"same relative path", []protocol.FileRename{move("dev", "new/dev"), move("base", "new/base")}, ""},
		{"specific move wins", []protocol.FileRename{move("dev", "other"), move("dev/kustomization.yaml", "overlays/dev/kustomization.yaml")}, "../../base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				slices.Reverse(tc.files)
				edit, err := h.server.WillRenameFiles(h.ctx, &protocol.RenameFilesParams{Files: tc.files})
				if err != nil {
					t.Fatal(err)
				}
				if tc.want == "" {
					if edit != nil {
						t.Fatalf("unchanged relative path got edits: %+v", edit)
					}
					continue
				}
				if edit == nil || len(edit.DocumentChanges) != 1 {
					t.Fatalf("want one document change, got %+v", edit)
				}
				doc := edit.DocumentChanges[0].(*protocol.TextDocumentEdit)
				if doc.TextDocument.URI != fileURI(path) || len(doc.Edits) != 1 {
					t.Fatalf("expected one edit to the original file, got %+v", doc)
				}
				got := doc.Edits[0].(*protocol.TextEdit)
				if got.NewText != tc.want || got.Range.Start.Character != 12 || got.Range.End.Character != 19 {
					t.Fatalf("moves %+v: got %+v, want %q replacing ../base", tc.files, got, tc.want)
				}
			}
		})
	}
}
