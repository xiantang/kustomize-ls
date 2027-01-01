// Package render builds a kustomization with the official Kustomize API
// (sigs.k8s.io/kustomize/api/krusty), offline and without plugins.
//
// Safety:
//   - Only built-in generators and transformers run (krusty defaults):
//     no exec plugins, no KRM functions, no Helm inflation.
//   - Files load only from within the kustomization root (LoadRestrictionsRootOnly).
//   - Before building, the kustomization graph is walked offline. Any remote
//     or unresolvable reference aborts the build, because Kustomize would
//     otherwise try to fetch it over the network (via git or HTTP).
//   - Unsaved editor buffers are used in place of the files on disk.
package render

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/types"
	"sigs.k8s.io/kustomize/kyaml/filesys"

	"github.com/xiantang/kustomize-ls/internal/document"
	"github.com/xiantang/kustomize-ls/internal/kustomize"
	"github.com/xiantang/kustomize-ls/internal/resolve"
	"github.com/xiantang/kustomize-ls/internal/workspace"
)

// ErrNotOffline means the kustomization (or one it includes) has a remote
// reference, which offline rendering cannot load.
var ErrNotOffline = errors.New("remote references cannot be rendered offline")

// Build renders the kustomization in dir (or the kustomization file at dir)
// and returns the resulting YAML stream.
func Build(ctx context.Context, dir string, fsys workspace.FS) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if kustomize.IsKustomizationFile(dir) {
		dir = filepath.Dir(dir)
	}
	files := resolve.KustomizationFilesIn(dir, fsys)
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: %w", dir, resolve.ErrNoKustomization)
	}
	if err := preflight(ctx, files[0], fsys); err != nil {
		return nil, err
	}

	opts := krusty.MakeDefaultOptions()
	opts.PluginConfig = types.DisabledPluginConfig() // builtins only; Helm disabled
	opts.LoadRestrictions = types.LoadRestrictionsRootOnly

	// krusty has no context API. Stop at file reads and between its
	// CPU-bound phases, preserving cancellation even if it wraps an error.
	fs := overlayFS{FileSystem: filesys.MakeFsOnDisk(), buffers: fsys, ctx: ctx}
	resources, err := krusty.MakeKustomizer(opts).Run(fs, dir)
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	if err != nil {
		return nil, err
	}
	return renderYAML(ctx, resources.AsYaml)
}

func renderYAML(ctx context.Context, asYAML func() ([]byte, error)) ([]byte, error) {
	out, err := asYAML()
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	return out, err
}

// preflight walks every kustomization reachable from start and fails on the
// first problem Kustomize would hit, before Kustomize can reach the network.
func preflight(ctx context.Context, start string, fsys workspace.FS) error {
	queue := []string{start}
	seen := map[string]bool{}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		k := queue[0]
		queue = queue[1:]
		abs, _ := filepath.Abs(k)
		if seen[abs] {
			continue
		}
		seen[abs] = true

		content, err := fsys.ReadFile(k)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := kustomize.Parse(content)
		if err != nil {
			return fmt.Errorf("%s: invalid YAML: %w", k, err)
		}
		for _, r := range f.Refs {
			if err := ctx.Err(); err != nil {
				return err
			}
			target, err := workspace.Resolve(k, r, fsys)
			switch {
			case errors.Is(err, resolve.ErrRemote):
				return fmt.Errorf("%s: %s %q: %w", k, r.Field, r.Value, ErrNotOffline)
			case err != nil:
				return fmt.Errorf("%s: %s %q: %w", k, r.Field, r.Value, err)
			}
			if r.Field.IsKustomizationEdge() && kustomize.IsKustomizationFile(target) {
				queue = append(queue, target)
			}
		}
	}
	return ctx.Err()
}

// overlayFS serves open editor buffers in place of disk files.
type overlayFS struct {
	filesys.FileSystem
	buffers workspace.FS
	ctx     context.Context
}

func (o overlayFS) ReadFile(path string) ([]byte, error) {
	if err := o.ctx.Err(); err != nil {
		return nil, err
	}
	return o.buffers.ReadFile(path)
}

func (o overlayFS) Exists(path string) bool {
	return o.FileSystem.Exists(path) || o.buffers.Kind(path) != document.KindNone
}
