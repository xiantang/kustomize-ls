# Records docs/demo/demo.gif. Run from the repository root:
#
#   docs/demo/setup.sh && vhs docs/demo/demo.tape
#
# Needs vhs, Neovim 0.11+ and Go. setup.sh copies docs/demo/repo to
# /tmp/kustomize-ls-demo, because the demo renames a file.

Output docs/demo/demo.gif

Require nvim

Set Shell "bash"
Set FontSize 20
Set Width 1300
Set Height 720
Set Padding 16
Set Theme "Catppuccin Mocha"
Set TypingSpeed 75ms
Set CursorBlink false

Hide
Type "export D=$PWD/docs/demo KUSTOMIZE_LS_BIN=/tmp/kustomize-ls-demo-bin/kustomize-ls" Enter
# /tmp is a symlink on macOS; use the real path so file names stay short.
Type "cd -P /tmp/kustomize-ls-demo && clear" Enter
Type "nvim -u $D/init.lua overlays/prod/kustomization.yaml" Enter
Sleep 2s
Show
Sleep 1s

# --- Hover and go to definition ---------------------------------------------
Hide
Type ":Caption K hover · gd go to definition" Enter
Show
Type "5G$"
Sleep 500ms
Type "K"
Sleep 2.5s
Type "gd"
Sleep 2s

# --- Find references: which overlays use this base? -------------------------
Hide
Type ":Caption grr which overlays use this base?" Enter
Show
Type "2G"
Sleep 500ms
Type "grr"
Sleep 3s
Type ":cclose" Enter
Sleep 500ms

# --- Rename a file and update its usages ------------------------------------
Hide
Type ":Caption grn rename a file, update every usage" Enter
Show
Type "5G$"
Sleep 500ms
Type "grn"
Sleep 800ms
Ctrl+U
Type "svc.yaml"
Sleep 500ms
Enter
Sleep 1.5s
Type ":silent wa | !ls base" Enter
Sleep 2.5s
Enter
Sleep 500ms

# --- Diagnostics as you type ------------------------------------------------
Hide
Type ":Caption diagnostics as you type" Enter
Type ":e overlays/prod/kustomization.yaml" Enter
Show
Sleep 800ms
Type "5Go- ../../bsae"
Escape
Sleep 2.5s
Type "u"
Sleep 800ms

# --- Render with the official Kustomize engine ------------------------------
Hide
Type ":Caption render offline, unsaved buffers included" Enter
Show
Type ":KustomizeBuild" Enter
Sleep 3.5s
Type ":q" Enter
Sleep 500ms

# --- Target-aware JSON patch completion -------------------------------------
Hide
Type ":Caption JSON patch completion from the patch target" Enter
Show
Type "7G$"
Sleep 500ms
Type "gd"
Sleep 1.2s
Type "Go"
Type "- op: "
Ctrl+X
Ctrl+O
Sleep 1.5s
Ctrl+Y
Sleep 400ms
Escape
Sleep 300ms
Type "o"
Type "  path: /spec/template/spec/"
Ctrl+X
Ctrl+O
Sleep 2.5s
Escape
Sleep 1s
