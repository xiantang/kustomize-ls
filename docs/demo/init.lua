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
vim.api.nvim_create_user_command('Caption', function(o)
  vim.g.demo_caption = o.args
  vim.cmd.redrawstatus()
  vim.api.nvim_echo({ { '' } }, false, {})
end, { nargs = '*' })

-- Keep the title visible until the tape starts the next action.
local title_window
vim.api.nvim_create_user_command('Scene', function(o)
  local line = '  ' .. o.args .. '  '
  local width = vim.fn.strdisplaywidth(line)
  local buf = vim.api.nvim_create_buf(false, true)
  vim.bo[buf].bufhidden = 'wipe'
  vim.api.nvim_buf_set_lines(buf, 0, -1, false, { '', line, '' })
  title_window = vim.api.nvim_open_win(buf, false, {
    relative = 'editor', width = width, height = 3,
    row = math.floor((vim.o.lines - 5) / 2),
    col = math.floor((vim.o.columns - width - 2) / 2),
    style = 'minimal', border = 'rounded', focusable = false,
  })
  vim.api.nvim_set_option_value('winhighlight', 'Normal:Title,FloatBorder:Title', { win = title_window })
end, { nargs = '+' })

vim.api.nvim_create_user_command('EndScene', function()
  vim.api.nvim_win_close(title_window, true)
end, {})

vim.o.statusline = ' %{expand("%:~:.")} %m%=%#Title#%{g:demo_caption}%* '

-- Display recent input in a transient badge above the lower-right statusline.
vim.api.nvim_set_hl(0, 'DemoKeys', { bg = '#09090b', fg = '#ffffff', bold = true })
vim.api.nvim_set_hl(0, 'DemoKeyEdge', { bg = '#09090b', fg = '#676773' })
local badge
local sequence = ''
local last_key = 0
local revision = 0
local names = {
  ['<C-X>'] = '⌃X', ['<C-O>'] = '⌃O', ['<C-Y>'] = '⌃Y',
  ['<C-U>'] = '⌃U', ['<Esc>'] = 'Esc', ['<CR>'] = '↵',
  ['<Space>'] = '␣',
}

local function hide_badge()
  if badge and vim.api.nvim_win_is_valid(badge) then
    vim.api.nvim_win_close(badge, true)
  end
  badge = nil
end

vim.on_key(function(_, typed)
  if not typed or typed == '' then return end
  revision = revision + 1
  local current = revision
  if vim.fn.mode() == 'c' or typed == ':' then
    sequence = ''
    vim.schedule(function()
      if current == revision then hide_badge() end
    end)
    return
  end

  local now = vim.uv.now()
  local key = vim.fn.keytrans(typed)
  local label = names[key] or key
  if now - last_key > 880 or vim.fn.strdisplaywidth(sequence) > 18 then
    sequence = ''
  end
  if sequence ~= '' and names[key] then sequence = sequence .. ' ' end
  sequence = sequence .. label
  last_key = now
  local line = '  ' .. sequence .. '  '
  vim.schedule(function()
    if current ~= revision then return end
    local config = {
      relative = 'editor', anchor = 'SE', row = vim.o.lines - 3,
      col = vim.o.columns - 2, width = vim.fn.strdisplaywidth(line), height = 1,
      border = 'rounded', style = 'minimal', focusable = false, zindex = 150,
    }
    if badge and vim.api.nvim_win_is_valid(badge) then
      vim.api.nvim_win_set_config(badge, config)
    else
      local buf = vim.api.nvim_create_buf(false, true)
      vim.bo[buf].bufhidden = 'wipe'
      badge = vim.api.nvim_open_win(buf, false, config)
      vim.wo[badge].winhighlight = 'Normal:DemoKeys,FloatBorder:DemoKeyEdge'
    end
    vim.api.nvim_buf_set_lines(vim.api.nvim_win_get_buf(badge), 0, -1, false, { line })
    vim.defer_fn(function()
      if current == revision then hide_badge() end
    end, 1540)
  end)
end)
