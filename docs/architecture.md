# kustomize-ls architecture

## Goals

- A standalone Language Server (LSP over JSON-RPC/stdio) for Kustomize, usable from Neovim and any other LSP client.
- JetBrains-style semantic navigation between kustomizations, bases, components and patches.
- Offline-first. No Kubernetes cluster. Never executes plugins, exec functions or any external program.
- Correctness and maintainability over feature count.

## Prior art (researched December 2026)

| Project | Kind | LSP library | YAML library | What we take |
|---|---|---|---|---|
| [helm-ls](https://github.com/mrjosh/helm-ls) (MIT) | Go LSP for Helm | `go.lsp.dev/protocol` v0.12 + `go.lsp.dev/jsonrpc2` v0.10 | goccy/go-yaml, yaml.v3, tree-sitter | Shows the go.lsp.dev stack working in a mature Go server; separate handler and document layers |
| [yayamlls](https://github.com/home-operations/yayamlls) (**AGPL-3.0**) | Go YAML LSP | `tliron/glsp` v0.2.2 (LSP 3.16) | goccy/go-yaml | `cmd/` + `internal/` layout; renderers kept behind an interface. **No code is copied** (license). |
| [Kustomize Navigator](https://github.com/moon-hex/kustomize-navigator) (Apache-2.0) | VS Code extension (TypeScript, not LSP) | VS Code API | JS YAML | Closest feature reference. Navigates `resources`, `bases`, `components`, `patches[].path`, `patchesStrategicMerge`, `patchesJson6902[].path`, `configurations`, `crds`, `generators`, `transformers`, and Flux `spec.path`. Keeps forward and back references (back references shown in hover). Treats `scheme://` as remote and converts `file://` to local. Shows warning diagnostics for missing targets. Has no explicit cycle guard. |
| Monokle Navigator, JetBrains Kubernetes plugin | IDE features | – | – | UX references: "downstream kustomizations", "navigation between Kustomize files and patches" |

Where we deliberately differ from Kustomize Navigator:

- Recognized kustomization filenames select the regular parser. In other YAML files, `internal/kustomize/flux.go` checks the Flux API group before parsing individual documents. Flux references participate in workspace navigation and rename. `ExternalArtifact` sources are mapped back to the repository through `ArtifactGenerator` copy rules, which `internal/workspace/flux.go` indexes per Git root (rescanned at most every 3 s, files re-parsed on size or mtime change). Only Kustomize include edges participate in cycle detection.
- A directory without a kustomization file resolves to *nothing*, not to a link to a file that doesn't exist.
- Cycle detection is an explicit part of the graph milestone.

## LSP library choice

| Option | Status | Notes |
|---|---|---|
| **`go.lsp.dev/protocol` v1.0.1** + `jsonrpc2` v1.0.1 + `uri` v1.0.1 | Chosen | LSP 3.18, generated from the official metaModel. BSD-3, released mid-2026. Server = embed `protocol.UnimplementedServer` and override methods. `protocol.NewServer(ctx, srv, jsonrpc2.NewStream(rwc))`. Union types are Go interfaces (e.g. `DefinitionResult` is `*Location`, `LocationSlice` or `DefinitionLinkSlice`). |
| `tliron/glsp` | Rejected | README says "early release". Tops out at LSP 3.17. Handler-struct style is fine, but it brings `commonlog`. |
| gopls `internal/protocol` | Not importable | Lives in an internal package. |

Verified API facts that shape the design:

- `protocol.Handlers` wraps the server in `jsonrpc2.AsyncHandler`, so **notifications and requests can run concurrently and finish out of order**. The document store therefore ignores updates whose version is older than the one it holds.
- Returning a nil `DefinitionResult` encodes as JSON `null`, the LSP "no result" answer.
- `protocol.Position.Character` is `uint32`. We advertise no `positionEncoding`, so it defaults to UTF-16.

All `go.lsp.dev` types stay inside `internal/lsp`, so replacing the library later only touches one package.

## YAML and Kustomize libraries

- `go.yaml.in/yaml/v3` (the maintained continuation of `gopkg.in/yaml.v3`, which kyaml also uses). `yaml.Node` gives 1-based `Line`/`Column` for every node. Comments and styles are kept, which matters for exact source ranges.
- `sigs.k8s.io/kustomize/api/konfig.RecognizedKustomizationFileNames()` decides which file names are kustomizations, so we follow upstream exactly.
- Rendering (later milestone) will use `sigs.k8s.io/kustomize/api/krusty` with plugins disabled and the root-only load restrictor. We never reimplement the engine.

## Layering

```
cmd/kustomize-ls          main: stdio transport, flags, logging to stderr
   │
internal/lsp              protocol adapter: lifecycle, ordered text sync, definition, references,
   │                      hover, completion, links, diagnostics worker, build command.
   │                      The only package importing go.lsp.dev/protocol; converts UTF-16 <-> byte offsets.
   ├── internal/document  thread-safe store of open buffers (versioned) + UTF-16/byte position mapping
   ├── internal/kustomize kustomization detection + parse into a model of Refs with byte ranges
   ├── internal/resolve   Ref value -> local target (file, or directory's kustomization file)
   ├── internal/uri       file:// URI <-> filesystem path
   ├── internal/workspace finds kustomization files under workspace roots; "who references X";
   │                      graph edges and cycle search; Index caches scans and parses
   ├── internal/check     diagnostics (syntax, duplicate keys, missing/ambiguous targets, cycles)
   ├── internal/complete  path completion from raw line text (works on incomplete YAML)
   └── internal/render    offline krusty build with preflight; plugins disabled
```

Rules:

- `kustomize` and `resolve` never import protocol packages. They work with `[]byte`, byte offsets and file system paths, so they can be unit-tested without LSP.
- File access goes through a small interface (`resolve.FS`), which `document.Store` implements: open buffers take priority over disk, so unsaved editor contents count.
- No package panics on bad input. Malformed YAML produces an error, and the server falls back to the last good parse of that document.

## Security posture

- Read-only file system access, only to paths named in kustomizations being edited.
- No network access. Remote resources (`https://`, `git@…`, `github.com/…?ref=`) are recognized and skipped.
- No exec plugins, KRM functions or Helm inflation ever run. Rendering uses krusty with built-in plugins only and the root-only load restrictor. An offline preflight rejects remote or unresolvable references before krusty runs, because Kustomize would otherwise fetch them with git or HTTP.
- `../` references are allowed (monorepos rely on them) because navigation only *opens* files. Symlinks are followed by `stat`. The path returned to the editor is the one the user wrote, cleaned lexically.
