local utils = require('foxcaves.utils')
local htmlgen = require('foxcaves.htmlgen')

local ngx = ngx
local table = table
local math = math
local io = io
local debug = debug
local string = string
local type = type
local tostring = tostring

local error_html =
    htmlgen.get_index_html():gsub(
        '<script.-src="/api/v1/system/client_config.js".->',
        '<script type="text/javascript">globalThis.FOXCAVES_CONFIG={no_render:true};'
    ):gsub(
        '</head>',
        [[
    <style>
        pre.prettyprint { border: 0px !important; }
        .errorline { background-color: #330000; }
        .linenums { list-style: decimal inside; padding-left: 0; }
        .linenums li::marker { color: #666; }
    </style>
    </head>
    ]]
    ):gsub('<body>.*</body>', '<body><div class="container">%%s</div></body>')

local M = {}
require('foxcaves.module_helper').setmodenv()

local function make_table_recurse(var, done, depth)
    depth = depth or 0
    local t = type(var)

    if depth > 1 then
        return htmlgen.escape_html(tostring(var))
    end

    if t == 'table' then
        if not done then
            done = {}
        end
        if not done[var] then
            done[var] = true
            local ret =
                {
                    depth == 0 and '' or htmlgen.escape_html(tostring(var)),
                    '<table class="table table-striped"><thead><tr><th scope="row">Name</th><th scope="row">Type</th><th scope="row">Value</th></tr></thead><tbody>',
                }
            for k, v in utils.sorted_pairs(var) do
                table.insert(
                    ret,
                    '<tr><td>' .. htmlgen.escape_html(tostring(k)) .. '</td><td>' .. htmlgen.escape_html(
                        type(v)
                    ) .. '</td><td>'
                )
                table.insert(ret, make_table_recurse(v, done, depth + 1))
                table.insert(ret, '</td></tr>')
            end
            table.insert(ret, '</tbody></table>')
            return table.concat(ret, '')
        end

        return tostring(var)
    elseif t == 'function' then
        return htmlgen.escape_html(tostring(var))
    else
        return htmlgen.escape_html(tostring(var):sub(1, 1024))
    end
end

local function get_function_code(info)
    local curr = info.currentline
    local startline = info.linedefined or -1 -- function start
    local endline = info.lastlinedefined or -1 -- function end
    local minline = math.max(curr - 5, 1) -- start of capture
    local maxline = curr + 5 -- end of capture
    if startline < 1 then
        startline = 1
    end

    if minline < startline then
        minline = startline
    end
    if maxline > endline then
        maxline = endline
    end

    if endline ~= -1 then
        local out =
            {
                "<h4 class='card-title'>Code</h4><div class='card-body'><pre class='prettyprint lang-lua'><ol class='linenums'>",
            }

        local source = info.source
        if source:sub(1, 1) == '@' then
            local fh = io.open(source:sub(2), 'r')
            if fh then
                source = fh:read('*a')
                fh:close()
            else
                source = nil
            end
        end
        if source then
            local srcPos = 1
            local function iter()
                if srcPos > #source then
                    return nil
                end

                local lineEnd = source:find('\n', srcPos, true)
                local line
                if lineEnd then
                    line = source:sub(srcPos, lineEnd - 1)
                    srcPos = lineEnd + 1
                else
                    line = source:sub(srcPos)
                    srcPos = #source + 1
                end
                return line
            end

            local funcStart
            for i = 1, minline - 1 do
                if (i == startline) then
                    funcStart = iter()
                else
                    iter()
                end
            end
            if (minline ~= startline) then
                table.insert(out, '<li value="' .. startline .. '">')
                table.insert(out, htmlgen.escape_html(funcStart))
                table.insert(out, "<span class='nocode'>\n...</span></li>")
            end
            for i = minline, maxline do
                if (curr == i) then
                    table.insert(out, '<li class="errorline" value="' .. i .. '">')
                else
                    table.insert(out, '<li value="' .. i .. '">')
                end
                table.insert(out, htmlgen.escape_html(iter()))
                if i < maxline then
                    table.insert(out, '</li>')
                end
            end
            if maxline ~= endline then
                local funcEnd
                for _ = maxline + 1, endline do
                    funcStart = iter()
                    if funcStart then
                        funcEnd = funcStart
                    else
                        break
                    end
                end
                table.insert(
                    out,
                    "<span class='nocode'>\n...</span></li><li value=\"" .. endline .. '">' .. htmlgen.escape_html(
                        funcEnd
                    ) .. '</li>'
                )
            else
                table.insert(out, '</li>')
            end
        else
            return 'Failed to read source'
        end
        table.insert(out, '</ol></pre></div>')
        return table.concat(out, '')
    end
    return ''
end

local function get_locals(level)
    if debug.getlocal(level + 1, 1) then
        local out = { "<h4 class='card-title'>Locals</h4><div class='card-text'>" }
        local tbl = {}
        for i = 1, 100 do
            local k, v = debug.getlocal(level + 1, i)
            if not k then
                break
            end
            tbl[k] = v
        end
        table.insert(out, make_table_recurse(tbl))
        table.insert(out, '</div>')
        return table.concat(out, '')
    end
    return ''
end

local function get_upvalues(func)
    if func and debug.getupvalue(func, 1) then
        local out = { "<h4 class='card-title'>Up values</h4><div class='card-text'>" }
        local tbl = {}
        for i = 1, 100 do
            local k, v = debug.getupvalue(func, i)
            if not k then
                break
            end
            tbl[k] = v
        end
        table.insert(out, make_table_recurse(tbl))
        table.insert(out, '</div>')
        return table.concat(out, '')
    end
    return ''
end

function M.make(err)
    local out =
        {
            "<div class='card border-primary mb-3'><div class='card-header'>Basic info</div><div class='card-body'>",
            string.format(
                [[<table class="table table-striped"><tbody>
                    <tr><th scope="col">Error</th><td>%s</td></tr>
                    <tr><th scope="col">User ID</th><td>%s</td></tr>
                    <tr><th scope="col">IP</th><td>%s</td></tr>
                    <tr><th scope="col">URL</th><td>%s</td></tr>
                    <tr><th scope="col">Route ID</th><td>%s</td></tr>
                    <tr><th scope="col">Request ID</th><td>%s</td></tr>]],
                htmlgen.escape_html(err),
                htmlgen.escape_html(ngx.ctx.user and ngx.ctx.user.id or 'N/A'),
                htmlgen.escape_html(ngx.var.remote_addr),
                htmlgen.escape_html(ngx.var.request_uri),
                htmlgen.escape_html(ngx.header['foxCaves-Route-ID'] or 'N/A'),
                htmlgen.escape_html(ngx.header['foxCaves-Request-ID'] or 'N/A')
            ),
            '</tbody></table></div></div>',
        }

    local cur
    for level = 2, 100 do
        cur = debug.getinfo(level)

        if not cur then
            break
        end

        table.insert(
            out,
            "<div class='card border-primary mb-3'><div class='card-header'>Level " .. tostring(
                level
            ) .. "</div><div class='card-body'>"
        )

        table.insert(
            out,
            "<h4 class='card-title'>Info</h4><div class='card-text'><ul><li>Where: " .. htmlgen.escape_html(
                cur.short_src
            ) .. '</li>'
        )
        if cur.currentline ~= -1 then
            table.insert(out, '<li>Line: ' .. cur.currentline .. '</li>')
        end
        table.insert(
            out,
            '<li>What: ' .. (cur.name and "In function '" .. htmlgen.escape_html(
                cur.name
            ) .. "'" or 'In main chunk') .. '</li></ul></div>'
        )

        table.insert(out, get_locals(level))
        table.insert(out, get_upvalues(cur.func))
        table.insert(out, get_function_code(cur))

        table.insert(out, '</div></div>')
    end
    return {
        traceback = debug.traceback(),
        html = error_html:format(table.concat(out, '')),
        err = err,
    }
end

return M
