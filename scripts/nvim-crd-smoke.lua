-- Headless end-to-end check for CRD schemas, run by scripts/nvim-smoke.sh
-- after editors/nvim/kustomize-ls.lua is loaded and
-- testdata/fixtures/crd/app/widget.yaml is opened. The Widget CRD comes from
-- the `crds:` entry of testdata/fixtures/crd/app/kustomization.yaml; the
-- Gadget CRD only from the crdPaths setting.
local function fail(msg)
  io.stderr:write('FAIL: ' .. msg .. '\n')
  vim.cmd('cquit 1')
end

local function attached(bufnr)
  return vim.wait(10000, function()
    return #vim.lsp.get_clients({ bufnr = bufnr, name = 'kustomize_ls' }) > 0
  end, 50)
end

-- request sends a request to kustomize_ls for the current buffer and
-- returns its result.
local function request(method, line, col)
  local client = vim.lsp.get_clients({ bufnr = 0, name = 'kustomize_ls' })[1]
  local params = {
    textDocument = { uri = vim.uri_from_bufnr(0) },
    position = { line = line, character = col },
  }
  local res, err = client:request_sync(method, params, 10000, 0)
  if not res or res.err then
    fail(('%s: %s'):format(method, vim.inspect(err or res.err)))
  end
  return res.result
end

local function labels(result)
  local items = result and (result.items or result) or {}
  local out = {}
  for _, it in ipairs(items) do
    out[#out + 1] = it.label
  end
  return out
end

local function find_line(needle)
  for i, line in ipairs(vim.api.nvim_buf_get_lines(0, 0, -1, false)) do
    local col = line:find(needle, 1, true)
    if col then
      return i - 1, col - 1
    end
  end
  fail(('no %q in %s'):format(needle, vim.api.nvim_buf_get_name(0)))
end

if not attached(0) then
  fail('kustomize_ls did not attach to ' .. vim.api.nvim_buf_get_name(0))
end

-- Hover on a key describes it from the schema.
local line, col = find_line('size:')
local hover = request('textDocument/hover', line, col + 1)
local text = hover and hover.contents and hover.contents.value or ''
if not text:find('Number of widget replicas', 1, true) then
  fail('hover on size: ' .. vim.inspect(hover))
end

-- Completion of keys under spec, skipping the ones already present.
vim.api.nvim_buf_set_lines(0, line + 1, line + 1, false, { '  ' })
local got = labels(request('textDocument/completion', line + 1, 2))
if not vim.tbl_contains(got, 'enabled') or vim.tbl_contains(got, 'size') then
  fail('key completion: ' .. vim.inspect(got))
end

-- Enum completion for a value.
vim.api.nvim_buf_set_lines(0, line + 1, line + 2, false, { '  color: ' })
got = labels(request('textDocument/completion', line + 1, 9))
if not vim.deep_equal(got, { 'red', 'blue' }) then
  fail('enum completion: ' .. vim.inspect(got))
end

-- Validation diagnostics as the buffer changes.
vim.api.nvim_buf_set_lines(0, line, line + 2, false, { '  size: three', '  colour: red' })
local function codes()
  local out = {}
  for _, d in ipairs(vim.diagnostic.get(0)) do
    out[#out + 1] = d.code
  end
  table.sort(out)
  return out
end
local ok = vim.wait(10000, function()
  return vim.deep_equal(codes(), { 'crd-type', 'crd-unknown-field' })
end, 50)
if not ok then
  fail('diagnostics: ' .. vim.inspect(vim.diagnostic.get(0)))
end

-- The crdPaths setting, delivered the way Neovim sends `settings`.
vim.cmd('edit testdata/fixtures/crd/standalone/gadget.yaml')
if not attached(0) then
  fail('kustomize_ls did not attach to gadget.yaml')
end
line, col = find_line('mode:')
if #labels(request('textDocument/completion', line, 8)) ~= 0 then
  fail('Gadget completed before crdPaths was set')
end
local client = vim.lsp.get_clients({ bufnr = 0, name = 'kustomize_ls' })[1]
client:notify('workspace/didChangeConfiguration', {
  settings = { ['kustomize-ls'] = { crdPaths = { 'testdata/fixtures/crd/schemas' } } },
})
vim.api.nvim_buf_set_lines(0, line, line + 1, false, { '  mode: ' })
got = labels(request('textDocument/completion', line, 8))
if not vim.deep_equal(got, { 'fast', 'slow' }) then
  fail('crdPaths enum completion: ' .. vim.inspect(got))
end

io.stdout:write('PASS: CRD hover, key and enum completion, diagnostics, crdPaths\n')
vim.cmd('qall!')
