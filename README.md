# kustomize-ls

[![CI](https://github.com/xiantang/kustomize-ls/actions/workflows/ci.yml/badge.svg)](https://github.com/xiantang/kustomize-ls/actions/workflows/ci.yml)

A Language Server for [Kustomize](https://kustomize.io), written in Go. It gives Neovim and any other LSP client semantic navigation between kustomizations, bases and resources.

- Standalone LSP server (JSON-RPC over stdio), not tied to one editor
- Offline: no cluster, no network, never runs plugins or external programs
- Understands unsaved editor buffers

> **Status:** all roadmap milestones (M1–M6) are implemented. See [ROADMAP.md](ROADMAP.md) for what's next and [docs/architecture.md](docs/architecture.md) for the design.

## Features

| Feature | Notes |
|---|---|
| **Go to definition** | On any local path entry: `resources`, `bases`, `components`, `crds`, `configurations`, `generators`, `transformers`, `validators`, `patches[].path`, `patchesJson6902[].path`, `patchesStrategicMerge`, `replacements[].path`, `configMapGenerator`/`secretGenerator` `files` (incl. `key=path`) / `envs` / `env`, `helmCharts` `valuesFile` / `additionalValuesFiles`, `openapi.path`. A directory opens its kustomization file. |
| **Find references** | On an entry: every entry in the workspace pointing at the same file. Elsewhere in a kustomization: every entry pointing at it ("which overlays use this base?"). In any other YAML file (e.g. `deployment.yaml`): the kustomizations that include it. |
| **Rename** | On a path entry (e.g. `- service.yaml`, `- ../../base`): moves the file or directory and rewrites every entry in the workspace that refers to it, keeping each entry's quoting and `./` style. Moving a directory to another depth also fixes the moved kustomizations' own `../` entries. |
| **Diagnostics** | Invalid YAML, duplicate keys, missing files, directories without (or with several) kustomization files, patches naming a directory, circular includes. Updated as you type and when files change on disk. |
| **Hover** | What an entry resolves to (or why not). Elsewhere, and in plain resource files: which kustomizations reference this file. |
| **Path completion** | Files and directories while typing a path field. |
| **JSON patch completion** | In a JSON 6902 patch file (`- op: … path: …`): operation keys, `op` values, and `path`/`from` pointer segments taken from the resources the patch targets (via the referencing kustomization's `target:` selector, following bases). |
| **Document links** | Clickable entries, for clients that use them. |
| **Render** | `kustomize-ls.build` command (`:KustomizeBuild` in Neovim): runs the official Kustomize build engine offline. Unsaved buffers are included. |

Common to all features:

- Editing features apply to files named `kustomization.yaml`, `kustomization.yml` or `Kustomization`. Other files get references and hover, plus completion in JSON patch files.
- Unsaved buffers take priority over disk.
- Positions are UTF-16 correct.
- Remote resources (`https://…`, `git@…`, `github.com/…?ref=…`) are recognized and never fetched.

### Rendering safety

`kustomize-ls.build` uses `sigs.k8s.io/kustomize/api/krusty` with:

- only built-in plugins: no exec plugins, KRM functions or Helm;
- loading restricted to the kustomization root.

Before building, it walks the kustomization graph offline. If any reference is remote or missing, it refuses to build, because Kustomize would otherwise try to fetch it with git or HTTP.

## Install

```sh
go install github.com/xiantang/kustomize-ls/cmd/kustomize-ls@latest
```

Requires Go 1.27+.

## Neovim (0.11+)

Try it with the bundled minimal config:

```sh
nvim -u editors/nvim/kustomize-ls.lua testdata/fixtures/basic/overlays/dev/kustomization.yaml
```

Then put the cursor on `../../base` and try:

- `gd` for go to definition;
- `grr` (Neovim's default mapping) for references;
- `K` for hover;
- `grn` (or your rename mapping) to rename the file and its usages;
- `:KustomizeBuild` to render the overlay.

Diagnostics show up automatically. To use it in your own config, copy the `vim.lsp.config('kustomize_ls', …)`/`vim.lsp.enable('kustomize_ls')` block and the `KustomizeBuild` command from [editors/nvim/kustomize-ls.lua](editors/nvim/kustomize-ls.lua).

## Other editors

Run `kustomize-ls` (stdio) for YAML files named `kustomization.yaml`, `kustomization.yml` or `Kustomization`.

Flags:

- `--log-file PATH`: append logs to a file. Logs go to stderr by default.
- `--version`: print the version and exit.

## Development

```sh
go vet ./...
go test -race ./...
scripts/nvim-smoke.sh   # headless Neovim end-to-end test
```

## License

Apache-2.0. See [LICENSE](LICENSE).
