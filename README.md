[![CI](https://github.com/xiantang/kustomize-ls/actions/workflows/ci.yml/badge.svg)](https://github.com/xiantang/kustomize-ls/actions/workflows/ci.yml)
[![Codecov](https://codecov.io/gh/xiantang/kustomize-ls/branch/main/graph/badge.svg)](https://codecov.io/gh/xiantang/kustomize-ls)
![Go version](https://img.shields.io/github/go-mod/go-version/xiantang/kustomize-ls)
![License](https://img.shields.io/github/license/xiantang/kustomize-ls)

<pre align="center">
 _              _                  _                _
| | ___   _ ___| |_ ___  _ __ ___ (_)_______       | |___
| |/ / | | / __| __/ _ \| '_ ` _ \| |_  / _ \_____ | / __|
|   <| |_| \__ \ || (_) | | | | | | |/ /  __/_____|| \__ \
|_|\_\\__,_|___/\__\___/|_| |_| |_|_/___\___|      |_|___/
</pre>

## Kustomize Language Server

kustomize-ls is a [Language Server Protocol](https://microsoft.github.io/language-server-protocol/) implementation for [Kustomize](https://kustomize.io), written in Go. It brings JetBrains-style Kustomize navigation (go to definition, find references, rename with usages, completion and diagnostics) to Neovim and any other LSP client.

- **Standalone**: one binary speaking LSP over stdio, not tied to an editor.
- **Offline**: no cluster, no network, never runs plugins or external programs.
- **Live**: unsaved editor buffers count everywhere, including rendering.

![kustomize-ls in Neovim: hover, go to definition, references, rename, diagnostics, rendering and JSON patch completion](docs/demo/demo.gif)

<sub>Recorded with [vhs](https://github.com/charmbracelet/vhs): `docs/demo/setup.sh && vhs docs/demo/demo.tape`.</sub>

<!-- vim-markdown-toc GFM -->

- [Getting Started](#getting-started)
  - [Installation](#installation)
  - [Integration with yaml-language-server](#integration-with-yaml-language-server)
- [Configuration options](#configuration-options)
- [Editor Config examples](#editor-config-examples)
  - [Neovim](#neovim)
    - [Built-in LSP setup](#built-in-lsp-setup)
    - [Rendering command](#rendering-command)
    - [nvim-tree renames](#nvim-tree-renames)
  - [Helix](#helix)
  - [coc.nvim](#cocnvim)
  - [Emacs eglot](#emacs-eglot)
- [Features](#features)
- [Rendering safety](#rendering-safety)
- [Contributing](#contributing)
- [License](#license)

<!-- vim-markdown-toc -->

## Getting Started

### Installation

There are no packaged releases yet. Install from source with Go 1.27+:

```bash
go install github.com/xiantang/kustomize-ls/cmd/kustomize-ls@latest
```

or build a checkout:

```bash
git clone https://github.com/xiantang/kustomize-ls
cd kustomize-ls
go install ./cmd/kustomize-ls
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`, then check with `kustomize-ls --version`.

### Integration with [yaml-language-server](https://github.com/redhat-developer/yaml-language-server)

kustomize-ls only understands Kustomize semantics. It is meant to run **next to** yaml-language-server, which provides schemas, YAML formatting and Kubernetes validation. Both servers can attach to the same buffer.

> [!TIP]
>
> If yaml-language-server validates kustomize patches against the Kubernetes schema, partial manifests such as strategic-merge patches report errors like `Missing property "selector"`. Don't apply the `kubernetes` schema to patch files, or filter those messages for them.

## Configuration options

kustomize-ls needs no configuration. Workspace folders come from the client, and the server finds kustomizations in them by itself.

One optional setting, passed as `initializationOptions` or through `workspace/didChangeConfiguration` (either top-level or under a `kustomize-ls` key):

| Setting | Effect |
| --- | --- |
| `crdPaths` | Files, directories or globs (`**` matches any depth) holding CustomResourceDefinitions. Relative paths are interpreted against each workspace folder. See [CRD schemas](#crd-schemas). |

```lua
-- Neovim
vim.lsp.config("kustomize_ls", { settings = { ["kustomize-ls"] = { crdPaths = { "crds/**/*.yaml" } } } })
```

Command-line flags:

| Flag | Effect |
| --- | --- |
| `--log-file PATH` | Append logs to a file instead of stderr. |
| `--version` | Print the version and exit. |
| `--stdio` | Accepted for compatibility with clients that pass it. stdio is always used. |

## Editor Config examples

Start `kustomize-ls` for YAML files. It provides its full feature set in files named `kustomization.yaml`, `kustomization.yml` or `Kustomization`. Flux Kustomization documents in other YAML files support definition, references, hover, document links, diagnostics and rename for `spec.path` and `spec.components`. The server interprets paths against the nearest Git root and components relative to the deployment path. For an `ExternalArtifact` source, it maps paths through the directory copy rules (`from: "@alias/dir/**"`, `to: "@artifact/dest/"`) of the `ArtifactGenerator` that produces it, choosing the generator nearest to the Flux file when several clusters share a name. Missing directories produce warnings for `GitRepository` and mapped `ExternalArtifact` sources. Paths from `OCIRepository`, `Bucket` and unmapped `ExternalArtifact` sources still navigate when they exist locally but are never reported as missing. For remaining YAML documents it answers references and hover, plus completion in JSON patch files and [CRD-backed](#crd-schemas) custom resources, and stays silent otherwise.

Neovim is tested end to end in CI. The other editor configs are examples.

### Neovim

Requires Neovim 0.11+. No plugins needed. Try it with the bundled minimal config:

```bash
nvim -u editors/nvim/kustomize-ls.lua testdata/fixtures/basic/overlays/dev/kustomization.yaml
```

Then put the cursor on `../../base` and use `gd` (definition), `grr` (references), `grn` (rename), `K` (hover), or `:KustomizeBuild`.

#### Built-in LSP setup

```lua
-- Kustomization files without an extension need a filetype.
vim.filetype.add({ filename = { Kustomization = "yaml" } })

vim.lsp.config("kustomize_ls", {
  cmd = { "kustomize-ls" },
  filetypes = { "yaml" },
  root_dir = function(bufnr, on_dir)
    local fname = vim.api.nvim_buf_get_name(bufnr)
    local name = vim.fs.basename(fname)
    local root = vim.fs.root(bufnr, { ".git" })
    if name == "kustomization.yaml" or name == "kustomization.yml" or name == "Kustomization" then
      on_dir(root or vim.fs.dirname(fname))
    elseif root then
      on_dir(root) -- other YAML in a repo: references, hover, patch completion
    end
  end,
})
vim.lsp.enable("kustomize_ls")
```

#### Rendering command

`:KustomizeBuild` renders the current kustomization into a read-only split. Copy the command from [editors/nvim/kustomize-ls.lua](editors/nvim/kustomize-ls.lua). It calls the `kustomize-ls.build` command:

```lua
client:request("workspace/executeCommand", {
  command = "kustomize-ls.build",
  arguments = { vim.uri_from_bufnr(0) },
}, handler, 0)
```

#### nvim-tree renames

Neither Neovim nor nvim-tree sends `workspace/willRenameFiles` by itself. To update kustomization entries when you rename files in nvim-tree, source [editors/nvim/nvim-tree-rename.lua](editors/nvim/nvim-tree-rename.lua) after `require("nvim-tree").setup(...)`:

```lua
dofile("/path/to/kustomize-ls/editors/nvim/nvim-tree-rename.lua")
```

### Helix

In `languages.toml`:

```toml
[language-server.kustomize-ls]
command = "kustomize-ls"

[[language]]
name = "yaml"
language-servers = ["yaml-language-server", "kustomize-ls"]
```

### coc.nvim

In `:CocConfig`:

```json
"languageserver": {
  "kustomize": {
    "command": "kustomize-ls",
    "filetypes": ["yaml"],
    "rootPatterns": [".git", "kustomization.yaml"]
  }
}
```

### Emacs eglot

eglot runs one server per major mode, so this replaces yaml-language-server in `yaml-mode` buffers:

```elisp
(with-eval-after-load 'eglot
  (add-to-list 'eglot-server-programs '(yaml-mode . ("kustomize-ls"))))
```

## Features

<details open>
  <summary>
    <b>Go-To-Definition</b>
  </summary>

| Field | Effect |
| --- | --- |
| Flux `spec.path`, `spec.components[]` | Opens the target kustomization, or its directory when Flux generates a kustomization. |
| `resources`, `bases`, `components` | Opens the file, or the directory's kustomization file (`kustomization.yaml` → `.yml` → `Kustomization`, as Kustomize does). |
| `patches[].path`, `patchesJson6902[].path`, `patchesStrategicMerge`, `replacements[].path` | Opens the patch or replacement file. |
| `crds`, `configurations`, `generators`, `transformers`, `validators` | Opens the file or kustomization. |
| `configMapGenerator` / `secretGenerator` `files` (incl. `key=path`), `envs`, `env` | Opens the data file. Only the path part of `key=path` is a link. |
| `helmCharts` `valuesFile` / `additionalValuesFiles`, `openapi.path` | Opens the file. |
| `helmGlobals` `chartHome` / `configHome` | Opens the directory. A directory that doesn't exist yet is not an error: kustomize creates it when pulling charts. |

Remote entries (`https://…`, `git@…`, `github.com/org/repo?ref=…`) are recognized and never fetched.

</details>

<details>
  <summary>
    <b>Find References</b>
  </summary>

| Cursor position | Effect |
| --- | --- |
| On a path entry | Every entry in the workspace pointing at the same target. |
| Elsewhere in a kustomization | Every entry including this kustomization ("which overlays use this base?"). |
| In any other YAML file (e.g. `deployment.yaml`) | The kustomization entries that include this file. |

</details>

<details>
  <summary>
    <b>Rename</b>
  </summary>

| Trigger | Effect |
| --- | --- |
| Rename on a path entry (`- service.yaml`, `- ../../base`) | Moves the file or directory and rewrites every entry in the workspace that refers to it, keeping each entry's quoting and `./` style. |
| Moving a directory to another depth | Also fixes the `../` entries inside the moved kustomizations. |
| Renaming in a file explorer (`workspace/willRenameFiles`) | The same entry updates, applied by the client. For nvim-tree, see [nvim-tree renames](#nvim-tree-renames). |

Rename refuses with a reason when the new name exists, is remote, or would move a directory into itself.

</details>

<details>
  <summary>
    <b>Autocomplete</b>
  </summary>

| Context | Effect |
| --- | --- |
| Path fields in a kustomization | Files and directories relative to the kustomization. Directories come first, and hidden entries appear only after typing `.`. `helmGlobals` fields offer directories only. |
| Path keys in a kustomization | `path` in `patches` / `patchesJson6902` / `replacements` items and under `openapi`; `files` / `envs` / `env` in generator items; `valuesFile` / `additionalValuesFiles` in `helmCharts` items; `chartHome` / `configHome` under `helmGlobals`. Accepting one inserts `key: ` (or `key:` plus a `- ` item line for lists) and re-opens completion for the path, in clients that run `editor.action.triggerSuggest`. |
| JSON 6902 patch files: keys | `op`, `path`, `value`, `from`, without the keys the operation already has. |
| JSON 6902 patch files: `op` | `add`, `remove`, `replace`, `move`, `copy`, `test`. |
| JSON 6902 patch files: `path` / `from` | JSON pointer segments from the resources the patch actually targets, found through the referencing kustomization's `target:` selector and its resources, following bases. |

</details>

<details>
  <summary>
    <b>Hover</b>
  </summary>

| Cursor position | Effect |
| --- | --- |
| On a path entry | What the entry resolves to, or why it doesn't. |
| Elsewhere in a kustomization, or in a resource file | How many kustomization entries reference this file. |

</details>

<details>
  <summary>
    <b>Diagnostics</b>
  </summary>

Updated as you type and when files change on disk:

| Code | Problem |
| --- | --- |
| `yaml-syntax` | Invalid YAML. |
| `duplicate-key` | A top-level key appears twice. |
| `not-found` | The referenced file or directory doesn't exist. |
| `no-kustomization` | A directory entry without a kustomization file. |
| `ambiguous-kustomization` | A directory with more than one kustomization file. |
| `not-a-file` | A patch or other file-only field names a directory. |
| `cycle` | Circular includes, e.g. `circular reference: . → ../b → .`. |

</details>

<details>
  <summary>
    <a name="crd-schemas"></a><b>CRD schemas</b>
  </summary>

CustomResourceDefinitions (`apiextensions.k8s.io/v1` or `v1beta1`) come from the `crdPaths` setting and from every file listed under `crds:` in a kustomization of the workspace. They are read from local files only and are never fetched from a cluster or URL. In YAML documents whose `apiVersion` and `kind` match a served CRD version:

| Feature | Effect |
| --- | --- |
| Completion | Keys from the schema at the cursor, including `metadata`, without the keys the mapping already has. Enum values and `true`/`false` after `key: `. |
| Hover | Type, whether it is required, the description and the enum values of the key under the cursor, and the CRD file it comes from. |
| Diagnostics | `crd-unknown-field` (warning), `crd-type` and `crd-enum` (errors). Required fields are not checked, because strategic-merge patches are partial. `$patch` and other patch directives are skipped. |
| JSON 6902 patches | `path` completion also offers schema fields when the patch `target:` names a CRD kind. |

</details>

<details>
  <summary>
    <b>Rendering</b>
  </summary>

The `kustomize-ls.build` command (`:KustomizeBuild` in Neovim) runs the official Kustomize build engine on the current kustomization and returns the rendered YAML. Unsaved buffers are included. See [Rendering safety](#rendering-safety).

</details>

<details>
  <summary>
    <b>Document links</b>
  </summary>

Every resolvable entry is a clickable link, for clients that show `textDocument/documentLink`.

</details>

All features report positions in UTF-16, as LSP requires, so lines with non-ASCII text such as CJK or emoji work correctly.

## Rendering safety

`kustomize-ls.build` uses `sigs.k8s.io/kustomize/api/krusty` with:

- only built-in plugins: no exec plugins, KRM functions or Helm;
- loading restricted to the kustomization root.

Before building, it walks the kustomization graph offline. If any reference is remote or missing, it refuses to build, because Kustomize would otherwise try to fetch it with git or HTTP.

## Contributing

Issues and pull requests are welcome. See [ROADMAP.md](ROADMAP.md) for what's planned and [docs/architecture.md](docs/architecture.md) for the design.

```bash
go vet ./...
go test -race ./...
scripts/nvim-smoke.sh   # headless Neovim end-to-end test
```

## License

kustomize-ls is open-source software licensed under the Apache-2.0 license. See [LICENSE](LICENSE).
