# Roadmap

See [docs/architecture.md](docs/architecture.md) for the research, library choices and layering.

## Milestones

| # | Milestone | Scope | Status |
|---|---|---|---|
| M1 | **Vertical slice: resources → definition** | Detect kustomization files. Parse `resources` with source ranges. Resolve local files and directories. `textDocument/definition`. Unsaved buffers. Neovim config + headless smoke test. | **Done** |
| M2 | Definition for all local path fields | `components`, `bases`, `patches[].path`, `patchesStrategicMerge`, `patchesJson6902[].path`, `configurations`, `crds`, `generators`, `transformers`, `validators`, `replacements[].path`, `configMapGenerator`/`secretGenerator` `files`/`envs`/`env`, `helmCharts` values files, `openapi.path` | **Done** |
| M3 | Workspace scan + dependency graph | Scan workspace folders for kustomization files. Forward and reverse edges. Identity via `EvalSymlinks`. Cycle detection. Updates on didChange/didSave/`workspace/didChangeWatchedFiles`. Bounded scan (skip hidden dirs, `node_modules`, `vendor`). | **Done**. `workspace.Index` caches directory scans (invalidated by watched-file events and saves; disabled for clients without file watching) and parses (revalidated by file size and mtime; open buffers always live). |
| M4 | `textDocument/references` | From a kustomization, list every entry that references it, or that references the entry under the cursor. | **Done**, including from plain resource files ("which kustomizations include this file?"). |
| M5 | Diagnostics | Missing local targets, directory without kustomization, ambiguous directory (more than one kustomization file), patches naming a directory, cycles, duplicate keys, malformed YAML. | **Done** |
| M6 | Rendering (read-only) | `krusty` build with plugins disabled, offline preflight, unsaved buffers. Exposed as the `kustomize-ls.build` command (`:KustomizeBuild` in Neovim). | **Done** |
| M7 | Flux Kustomizations | Navigate and rename local source paths and components. | **Done** |
| Later | | Hover, path completion and `documentLink` are **done**. | **Done** |

**CRD schemas from configurable paths** (first slice done). CustomResourceDefinitions come from the `crdPaths` setting (files, directories, globs) and the files kustomizations list under `crds:`. Their schemas drive key and enum completion, hover and validation (unknown fields, types, enums) of custom resources and strategic-merge patches, and JSON 6902 `path` completion for CRD targets. Parsed offline only, never fetched from a cluster or URL. Next: go to definition from a field to its CRD schema, `required` checks for full resources (not patches), and validation for JSON 6902 `value`s.

Future Flux work includes `dependsOn` navigation, source-path completion, and updating `ArtifactGenerator` copy rules when a copied directory moves.

**Out of scope (by decision):**

- Fetching or displaying remote resources. Offline-first is a core principle.

Each milestone ships only when its acceptance tests pass. Nothing from a later milestone is built early.

## MVP acceptance criteria (M1–M4 + Neovim config)

1. **Detection:** Given files named `kustomization.yaml`, `kustomization.yml` and `Kustomization`, the server treats them as kustomizations. Any other file name gets no Kustomize features.
2. **Source locations:** Every path entry the server understands has an exact source range (line, UTF-16 start/end character), including quoted values, flow sequences and non-ASCII text.
3. **Resolution:** A local entry resolves to a file, or to the directory's kustomization file (in konfig order). Remote entries, missing targets and directories without a kustomization resolve to nothing, without an error.
4. **Definition:** Go to definition on any supported path entry opens the resolved target. Anywhere else it returns `null`.
5. **References:** Go to references on a kustomization or resource file lists the referencing entries in all kustomizations in the workspace, including when several overlays share one base.
6. **Graph safety:** Circular references never hang or crash the server, and they are reported (M5).
7. **Unsaved buffers:** The contents of open, unsaved buffers take priority over disk for parsing and resolution. Out-of-order notifications never replace newer content with older content.
8. **Robustness:** Malformed YAML, multi-document files, empty files, symlinks and `../` paths never panic the server.
9. **Neovim:** `editors/nvim/kustomize-ls.lua` starts the server with built-in `vim.lsp.config`/`vim.lsp.enable` (Neovim 0.11+). No plugins required.
10. **Quality:** `go vet ./...` and `go test -race ./...` pass.

## M1 (vertical slice) acceptance criteria

- [x] Opening `testdata/fixtures/basic/overlays/dev/kustomization.yaml` in Neovim and running go to definition on `- ../../base` opens `testdata/fixtures/basic/base/kustomization.yaml`. Checked headlessly by `scripts/nvim-smoke.sh`.
- [x] Definition on a file entry (`- deployment.yaml`) opens that file at 0:0.
- [x] A directory entry resolves to `kustomization.yaml`, `kustomization.yml` or `Kustomization`, in that order.
- [x] Missing targets, remote URLs and directories without a kustomization return `null` with no JSON-RPC error.
- [x] The cursor anywhere within the entry's value (including on its quotes) triggers navigation. Positions are UTF-16, checked with CJK and emoji (surrogate pair) content.
- [x] Unsaved buffer content is used: an entry added only in the buffer resolves.
- [x] Malformed YAML in the buffer falls back to the last good parse. With none, the result is `null`.
- [x] Two overlays referencing one base, nested bases and a circular a↔b fixture all resolve one hop without hanging.
- [x] Concurrent didChange + definition under `go test -race` is clean, and stale versions are ignored.
- [x] `go vet ./...` and `go test -race ./...` pass.

## Technical risks and limitations

| Risk | Impact | Mitigation |
|---|---|---|
| yaml.v3 has no error recovery: half-typed YAML fails to parse entirely | Navigation stops working mid-edit | Keep the last good parse per document. A tolerant tree-sitter parser could come later if needed. |
| yaml.v3 `Column` unit for non-ASCII text | Off-by-N ranges | Ranges are computed from the raw line bytes, using Column only to find the token start. Unit tests pin the behavior with CJK and emoji. |
| UTF-16 vs byte offsets | Wrong cursor hit-testing | One conversion module (`document/position.go`) with exhaustive tests, used only at the LSP boundary |
| `go.lsp.dev` v1 is new (2026) and may change API | Upgrade churn | All protocol types are confined to `internal/lsp` |
| Rendering could reach the network (git/HTTP for remote resources) | Breaks offline-first, runs `git` | Offline preflight refuses remote or unresolvable references before calling krusty. Plugins, KRM functions and Helm are disabled. Covered by tests. |
| Async handler dispatch reorders notifications | Older content overwrites newer, or a request misses the preceding change | `internal/lsp/transport.go` runs text sync inline, in wire order. Only requests run concurrently. The versioned store also ignores stale versions. |
| jsonrpc2 v1.0.1 data race: CancelHandler + synchronous dispatch + request pooling | Race (found by `-race`) | Inline methods bypass CancelHandler, and requests call `Async` before it (see transport.go). Worth reporting upstream. |
| Remote resources (git, https, oci) | Can't navigate offline | Recognized and skipped. A later version may show them as document links. |
| Large monorepos | Slow indexing (M3) | Lazy, bounded scan. Index only kustomization files. Incremental updates. |
| Symlink loops / aliasing | Infinite walks, duplicate graph nodes (M3) | `EvalSymlinks` identity + visited sets |
| Kustomize semantics drift (new fields, file names) | Missed references | Reuse `konfig` and `api/types` instead of hard-coding where practical |
| Clients that only send didSave or watch files | Stale views | Full sync now. Watched files in M3. |
| Ambiguous directory (several kustomization files) | Kustomize itself errors | M1 picks the first in konfig order. M5 reports a diagnostic. |
