local router = require('foxcaves.router')
local error_html = require('foxcaves.error_html')

local type = type
local ngx = ngx
local tostring = tostring
local xpcall = xpcall

ngx.log(ngx.WARN, 'USING DEBUG EXECUTOR')

return function()
    local isok, err_info = xpcall(router.execute, error_html.make)
    if not isok then
        ngx.header['Content-Type'] = 'text/html'
        if type(err_info) ~= 'table' then
            return isok, tostring(err_info), nil
        end
        return isok, tostring(err_info.err) .. '\n' .. tostring(err_info.traceback), err_info.html
    end
    return true
end
