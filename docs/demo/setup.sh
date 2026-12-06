#!/usr/bin/env bash
# Builds kustomize-ls and copies the demo repo into a fresh git repository, so
# every recording starts from the same state (the demo renames a file).
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
out="${1:-/tmp/kustomize-ls-demo}"

go build -o "$out-bin/kustomize-ls" "$root/cmd/kustomize-ls"

rm -rf "$out"
cp -R "$root/docs/demo/repo" "$out"
git -C "$out" init -q
git -C "$out" add -A
git -C "$out" -c user.name=demo -c user.email=demo@example.com commit -qm init
