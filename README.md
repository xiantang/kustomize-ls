# kustomize-ls

A Language Server for [Kustomize](https://kustomize.io), written in Go. It gives Neovim and any other LSP client semantic navigation between kustomizations, bases and resources.

- Standalone LSP server (JSON-RPC over stdio), not tied to one editor
- Offline: no cluster, no network, never runs plugins or external programs
- Understands unsaved editor buffers

> **Status: early.** Go to definition and find references work for local `resources` entries and patch file references. See [ROADMAP.md](ROADMAP.md) for what's next and [docs/architecture.md](docs/architecture.md) for the design.

## Features

| Feature | Status |
|---|---|
| Detect `kustomization.yaml`, `kustomization.yml`, `Kustomization` | ✅ |
| Go to definition: `resources` entry → file, or the directory's kustomization file | ✅ |
| Unsaved buffers take priority over disk | ✅ |
| Go to definition: patch files (`patches[].path`, `patchesJson6902[].path`, `patchesStrategicMerge`) | ✅ |
| `components`, `bases`, generators … definition | planned (M2) |
| Find references: entry under cursor → every entry pointing at the same file; elsewhere → every entry pointing at this kustomization ("which overlays use this base?") | ✅ |
| Diagnostics for missing references and cycles | planned (M5) |

Remote resources (`https://…`, `git@…`, `github.com/…?ref=…`) are recognized and skipped.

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

Then put the cursor on `../../base` and press `gd` for go to definition, or `grr` (Neovim's default mapping) for references. To use it in your own config, copy the `vim.lsp.config('kustomize_ls', …)` and `vim.lsp.enable('kustomize_ls')` block from [editors/nvim/kustomize-ls.lua](editors/nvim/kustomize-ls.lua).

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
