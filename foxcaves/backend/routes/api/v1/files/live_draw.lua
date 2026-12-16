local utils = require('foxcaves.utils')
local WS_URL = ngx.re.gsub(require('foxcaves.config').http.app_url, '^http', 'ws')

local ngx = ngx

R.register_route(
    '/api/v1/files/{file}/live_draw',
    'GET',
    R.make_route_opts({ allow_guest = true }),
    function(route_vars)
        local session = ngx.var.arg_session
        if not session then
            return utils.api_error('Missing session', 400)
        end

        return { url = WS_URL .. '/api/v1/ws/live_draw?file=' .. route_vars.file .. '&session=' .. session }
    end,
    {
        description = 'Get live draw URL for a file',
        tags = { 'file' },
        parameters = { {
            name = 'file',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The file to draw on',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'Live draw URL retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'url' },
                            properties = {
                                url = {
                                    description = 'The WebSocket URL for live drawing',
                                    type = 'string',
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
