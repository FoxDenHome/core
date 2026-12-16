local router = require('foxcaves.router')
local error_html = require('foxcaves.error_html')
local TRACE_DIR = require('foxcaves.consts').TRACE_DIR
local random = require('foxcaves.random')

local type = type
local tostring = tostring
local xpcall = xpcall
local ngx = ngx
local io = io

return function()
    local request_id = random.uuid_v4()

    ngx.header['foxCaves-Request-ID'] = request_id
    local isok, err_info = xpcall(router.execute, error_html.make)
    if not isok then
        if type(err_info) ~= 'table' then
            return isok, tostring(err_info), nil
        end

        local log_filename = TRACE_DIR .. '/' .. request_id .. '.html'
        local file, file_err = io.open(log_filename, 'w')
        if file then
            file:write(err_info.html)
            file:close()
        else
            ngx.log(ngx.ERR, 'Could not write error log to ' .. log_filename .. ': ' .. tostring(file_err))
        end

        return isok, tostring(err_info.err) .. '\n' .. tostring(err_info.traceback), nil
    end
    return true
end
