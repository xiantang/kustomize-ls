-- Neovim config for recording the demo GIF (docs/demo/demo.tape). Loads the
-- bundled kustomize-ls config plus cosmetic settings for the recording.
local here = vim.fs.dirname(debug.getinfo(1, 'S').source:sub(2))
dofile(here .. '/../../editors/nvim/kustomize-ls.lua')

vim.o.swapfile = false
-- The tape types indentation itself.
vim.cmd('filetype indent off')
vim.o.autoindent = false
vim.o.number = true
vim.o.signcolumn = 'yes'
vim.o.laststatus = 3
vim.o.showmode = false
vim.o.ruler = false
vim.o.shortmess = vim.o.shortmess .. 'IF'
vim.o.completeopt = 'menuone,noinsert'
vim.o.termguicolors = true
pcall(function() vim.o.winborder = 'rounded' end)
pcall(vim.cmd.colorscheme, 'habamax')

vim.diagnostic.config({ virtual_text = true, update_in_insert = true })

-- A caption on the right of the statusline says what each scene shows. The
-- tape sets it with :Caption inside Hide/Show so the command isn't recorded.
vim.g.demo_caption = ''
vim.o.statusline = ' %{expand("%:~:.")} %m%=%#Title#%{g:demo_caption}%* '
vim.api.nvim_create_user_command('Caption', function(o)
  vim.g.demo_caption = o.args
  vim.cmd.redrawstatus()
  vim.api.nvim_echo({ { '' } }, false, {})
end, { nargs = '*' })
