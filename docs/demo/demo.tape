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
Set TypingSpeed 82ms
Set CursorBlink false

Hide
Type "export D=$PWD/docs/demo KUSTOMIZE_LS_BIN=/tmp/kustomize-ls-demo-bin/kustomize-ls" Enter
# /tmp is a symlink on macOS; use the real path so file names stay short.
Type "cd -P /tmp/kustomize-ls-demo && clear" Enter
Type "nvim -u $D/init.lua overlays/prod/kustomization.yaml" Enter
Sleep 2.2s

# --- Hover and go to definition ---------------------------------------------
Type ":Caption K hover · gd go to definition" Enter
Type ":Scene Hover" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type "5G$"
Sleep 550ms
Type "K"
Sleep 2.75s
Hide
Type ":Scene Go to definition" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type "gd"
Sleep 2.2s

# --- Find references: which overlays use this base? -------------------------
Hide
Type ":Caption grr which overlays use this base?" Enter
Type ":Scene Find references" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type "2G"
Sleep 550ms
Type "grr"
Sleep 3.3s
Type ":cclose" Enter
Sleep 550ms

# --- Rename a file and update its usages ------------------------------------
Hide
Type ":Caption grn rename a file, update every usage" Enter
Type ":Scene Rename a file" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type "5G$"
Sleep 550ms
Type "grn"
Sleep 880ms
Ctrl+U
Type "svc.yaml"
Sleep 550ms
Enter
Sleep 1.65s
Type ":silent wa | !ls base" Enter
Sleep 2.75s
Enter
Sleep 550ms

# --- Diagnostics as you type ------------------------------------------------
Hide
Type ":Caption diagnostics as you type" Enter
Type ":e overlays/prod/kustomization.yaml" Enter
Type ":Scene Live diagnostics" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Sleep 880ms
Type "5Go- ../../bsae"
Escape
Sleep 2.75s
Type "u"
Sleep 880ms

# --- Render with the official Kustomize engine ------------------------------
Hide
Type ":Caption render offline, unsaved buffers included" Enter
Type ":Scene Render an overlay" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type ":KustomizeBuild" Enter
Sleep 3.85s
Type ":q" Enter
Sleep 550ms

# --- Target-aware JSON patch completion -------------------------------------
Hide
Type ":Caption JSON patch completion from the patch target" Enter
Type ":Scene JSON patch completion" Enter
Show
Sleep 1.65s
Hide
Type ":EndScene" Enter
Show
Type "7G$"
Sleep 550ms
Type "gd"
Sleep 1.32s
Type "Go"
Type "- op: "
Ctrl+X
Ctrl+O
Sleep 1.65s
Ctrl+Y
Sleep 440ms
Escape
Sleep 330ms
Type "o"
Type "  path: /spec/template/spec/"
Ctrl+X
Ctrl+O
Sleep 2.75s
Escape
Sleep 1.1s
