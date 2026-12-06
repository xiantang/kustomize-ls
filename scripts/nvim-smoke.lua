-- Headless end-to-end check, run by scripts/nvim-smoke.sh after the config in
-- editors/nvim/kustomize-ls.lua is loaded and the overlay file is opened.
local function fail(msg)
  io.stderr:write('FAIL: ' .. msg .. '\n')
  vim.cmd('cquit 1')
end

local ok = vim.wait(10000, function()
  return #vim.lsp.get_clients({ bufnr = 0, name = 'kustomize_ls' }) > 0
end, 50)
if not ok then
  fail('kustomize_ls did not attach to ' .. vim.api.nvim_buf_get_name(0))
end

-- :KustomizeBuild opens the rendered overlay in a new window.
local wins = #vim.api.nvim_list_wins()
vim.cmd('KustomizeBuild')
ok = vim.wait(10000, function()
  if #vim.api.nvim_list_wins() <= wins then
    return false
  end
  local text = table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), '\n')
  return text:find('name: dev-app', 1, true) ~= nil
end, 50)
if not ok then
  fail(':KustomizeBuild did not show the rendered overlay')
end
vim.cmd('close')

-- Put the cursor in the middle of the `../../base` entry.
local lnum
for i, line in ipairs(vim.api.nvim_buf_get_lines(0, 0, -1, false)) do
  if line:find('../../base', 1, true) then
    lnum = i
    break
  end
end
if not lnum then
  fail('no ../../base entry in buffer')
end
local col = vim.api.nvim_buf_get_lines(0, lnum - 1, lnum, false)[1]:find('base', 1, true)
vim.api.nvim_win_set_cursor(0, { lnum, col })

local start = vim.api.nvim_buf_get_name(0)
vim.lsp.buf.definition()

local want = 'base/kustomization.yaml'
ok = vim.wait(10000, function()
  local name = vim.api.nvim_buf_get_name(0)
  return name ~= start and vim.endswith(name, want)
end, 50)
if not ok then
  fail(('definition did not open %s; current buffer: %s'):format(want, vim.api.nvim_buf_get_name(0)))
end

io.stdout:write('PASS: :KustomizeBuild rendered; ' .. vim.fn.fnamemodify(start, ':.') .. ' -> ' .. vim.fn.fnamemodify(vim.api.nvim_buf_get_name(0), ':.') .. '\n')
vim.cmd('qall!')
