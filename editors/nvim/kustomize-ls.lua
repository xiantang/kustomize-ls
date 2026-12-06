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
  -- Kustomization files get every feature. Other YAML files in a git
  -- repository get references and hover ("which kustomizations include this
  -- file?"); the server stays silent on them otherwise.
  root_dir = function(bufnr, on_dir)
    local fname = vim.api.nvim_buf_get_name(bufnr)
    local name = vim.fs.basename(fname)
    local root = vim.fs.root(bufnr, { '.git' })
    if name == 'kustomization.yaml' or name == 'kustomization.yml' or name == 'Kustomization' then
      on_dir(root or vim.fs.dirname(fname))
    elseif root then
      on_dir(root)
    end
  end,
})
vim.lsp.enable('kustomize_ls')

-- :KustomizeBuild renders the current kustomization (offline, no plugins)
-- into a read-only split.
vim.api.nvim_create_user_command('KustomizeBuild', function()
  local bufnr = vim.api.nvim_get_current_buf()
  local client = vim.lsp.get_clients({ bufnr = bufnr, name = 'kustomize_ls' })[1]
  if not client then
    vim.notify('kustomize_ls is not attached to this buffer', vim.log.levels.WARN)
    return
  end
  local params = { command = 'kustomize-ls.build', arguments = { vim.uri_from_bufnr(bufnr) } }
  client:request('workspace/executeCommand', params, function(err, result)
    if err then
      vim.notify(err.message, vim.log.levels.ERROR)
      return
    end
    vim.cmd('vnew')
    local out = vim.api.nvim_get_current_buf()
    vim.bo[out].buftype = 'nofile'
    vim.bo[out].bufhidden = 'wipe'
    vim.bo[out].swapfile = false
    vim.api.nvim_buf_set_lines(out, 0, -1, false, vim.split(result, '\n', { trimempty = true }))
    vim.bo[out].modifiable = false
    vim.bo[out].filetype = 'yaml'
  end, bufnr)
end, { desc = 'Render the current kustomization (kustomize build)' })

-- Neovim 0.11+ maps `grr`, `gri`, etc. by default; `gd` is mapped here too
-- for this standalone config. Remove if your config already maps it.
vim.api.nvim_create_autocmd('LspAttach', {
  callback = function(args)
    vim.keymap.set('n', 'gd', vim.lsp.buf.definition, { buffer = args.buf, desc = 'Go to definition' })
  end,
})
