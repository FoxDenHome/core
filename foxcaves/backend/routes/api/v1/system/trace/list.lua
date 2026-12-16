local table = table
local lfs = require('lfs')
local TRACE_DIR = require('foxcaves.consts').TRACE_DIR

R.register_route(
    '/api/v1/system/traces',
    'GET',
    R.make_route_opts_admin(),
    function()
        local items = {}
        for file in lfs.dir(TRACE_DIR) do
            if file:sub(1, 1) ~= '.' and file:sub(-5) == '.html' then
                local attributes = lfs.attributes(TRACE_DIR .. '/' .. file)
                table.insert(items, {
                    request_id = file:sub(1, -6),
                    size = attributes.size,
                    time = attributes.modification,
                })
            end
        end
        table.sort(items, function(a, b)
            return a.time > b.time
        end)
        return {
            offset = 0,
            count = #items,
            total = #items,
            items = items,
        }
    end,
    {
        description = 'Get a list of error traces',
        tags = { 'system' },
        parameters = { {
            name = 'offset',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The offset at which to begin listing error traces',
            required = false,
        }, {
            name = 'limit',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The maximum number of error traces to list',
            required = false,
        } },
        responses = {
            ['200'] = {
                description = 'Error traces listed successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'offset', 'count', 'total', 'items' },
                            properties = {
                                offset = {
                                    description = 'The offset at which the error traces were listed',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                count = {
                                    description = 'The number of error traces returned',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                total = {
                                    description = 'The total number of error traces',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                items = {
                                    type = 'array',
                                    items = {
                                        type = 'object',
                                        required = { 'request_id', 'size', 'time' },
                                        properties = {
                                            request_id = {
                                                description = 'The request ID of the error trace',
                                                type = 'string',
                                                format = 'uuid',
                                            },
                                            size = {
                                                description = 'The size of the error trace file in bytes',
                                                type = 'number',
                                                format = 'int64',
                                                minimum = 0,
                                            },
                                            time = {
                                                description = 'The time of the error trace as a Unix timestamp',
                                                type = 'number',
                                                format = 'int64',
                                            },
                                        },
                                    },
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
