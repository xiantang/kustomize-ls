#!/usr/bin/env bash
# Headless Neovim end-to-end tests. First the vertical slice:
# open an overlay kustomization, go to definition on `../../base`, and expect
# base/kustomization.yaml to open.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

bin_dir="$(mktemp -d)"
trap 'rm -rf "$bin_dir"' EXIT
go build -o "$bin_dir/kustomize-ls" ./cmd/kustomize-ls

# Guard against a hung editor when coreutils timeout is available.
to=()
if command -v timeout >/dev/null; then to=(timeout 60); fi

KUSTOMIZE_LS_BIN="$bin_dir/kustomize-ls" \
  ${to[@]+"${to[@]}"} nvim --headless --clean -u editors/nvim/kustomize-ls.lua \
  testdata/fixtures/basic/overlays/dev/kustomization.yaml \
  -c 'luafile scripts/nvim-smoke.lua'

# CRD schemas: hover, completion, diagnostics and the crdPaths setting.
KUSTOMIZE_LS_BIN="$bin_dir/kustomize-ls" \
  ${to[@]+"${to[@]}"} nvim --headless --clean -u editors/nvim/kustomize-ls.lua \
  testdata/fixtures/crd/app/widget.yaml \
  -c 'luafile scripts/nvim-crd-smoke.lua'
