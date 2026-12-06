-- Minimal Neovim (0.11+) configuration for kustomize-ls. No plugins needed.
--
-- Use it standalone:
--   nvim -u editors/nvim/kustomize-ls.lua path/to/kustomization.yaml
-- or copy the vim.lsp.config/vim.lsp.enable block into your init.lua.
--
-- The server binary is taken from $KUSTOMIZE_LS_BIN, else `kustomize-ls` on $PATH.

local cmd = vim.env.KUSTOMIZE_LS_BIN or 'kustomize-ls'

-- Kustomization files without an extension (`Kustomization`) need a filetype.
vim.filetype.add({ filename = { Kustomization = 'yaml' } })

vim.lsp.config('kustomize_ls', {
  cmd = { cmd },
  filetypes = { 'yaml' },
  -- Only attach to kustomization files; other YAML is left to other servers.
  root_dir = function(bufnr, on_dir)
    local name = vim.fs.basename(vim.api.nvim_buf_get_name(bufnr))
    if name == 'kustomization.yaml' or name == 'kustomization.yml' or name == 'Kustomization' then
      on_dir(vim.fs.root(bufnr, { '.git' }) or vim.fs.dirname(vim.api.nvim_buf_get_name(bufnr)))
    end
  end,
})
vim.lsp.enable('kustomize_ls')

-- Neovim 0.11+ maps `grr`, `gri`, etc. by default; `gd` is mapped here too
-- for this standalone config. Remove if your config already maps it.
vim.api.nvim_create_autocmd('LspAttach', {
  callback = function(args)
    vim.keymap.set('n', 'gd', vim.lsp.buf.definition, { buffer = args.buf, desc = 'Go to definition' })
  end,
})
