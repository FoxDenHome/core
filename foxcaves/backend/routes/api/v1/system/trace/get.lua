local ngx = ngx
local io = io
local tostring = tostring
local utils = require('foxcaves.utils')
local TRACE_DIR = require('foxcaves.consts').TRACE_DIR

R.register_route(
    '/api/v1/system/traces/{request_id}',
    'GET',
    R.make_route_opts_admin(),
    function(route_vars)
        local request_id = route_vars.request_id
        if not request_id then
            return utils.api_error('Empty request ID', 400)
        end

        request_id = request_id:lower()
        if not utils.is_valid_uuid(request_id) then
            return utils.api_error('Invalid request ID', 400)
        end

        local file, err = io.open(TRACE_DIR .. '/' .. request_id .. '.html', 'r')
        if not file then
            return utils.api_error('Error trace could not be loaded: ' .. tostring(err), 404)
        end
        local content = file:read('*a')
        file:close()

        ngx.header['Content-Type'] = 'text/html; charset=utf-8'
        ngx.say(content)
        ngx.eof()
    end,
    {
        description = 'Get an error trace by its request id',
        tags = { 'system' },
        parameters = { {
            name = 'request_id',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The request id of the error trace to retrieve',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'Error trace retrieved successfully',
                content = {
                    ['text/html'] = {},
                },
            },
        },
    }
)
