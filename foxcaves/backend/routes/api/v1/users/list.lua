local user_model = require('foxcaves.models.user')
local utils = require('foxcaves.utils')
local ngx = ngx
local next = next
local tonumber = tonumber
local table_insert = table.insert

local STATUS_QUERIES = {
    all = '1 = 1',
    pending = 'email_valid > 0 AND approved = 0',
    approved = 'approved > 0',
    unverified = 'email_valid = 0',
}

local function escape_like(str)
    return (str:gsub('[\\%%_]', '\\%0'))
end

R.register_route(
    '/api/v1/users',
    'GET',
    R.make_route_opts_admin({ disable_api_key = true }),
    function()
        local query_options = {
            offset = tonumber(ngx.var.arg_offset or '0'),
            limit = tonumber(ngx.var.arg_limit or '0'),
            order_by = {
                column = 'created_at',
                desc = true,
            },
        }

        local status = ngx.var.arg_status
        if ngx.var.arg_approval_queue then
            status = 'pending'
        end
        local query = STATUS_QUERIES[status or 'all']
        if not query then
            return utils.api_error('status invalid')
        end

        local search = ngx.var.arg_search and ngx.unescape_uri(ngx.var.arg_search) or ''
        local items, total
        if search ~= '' then
            query = query .. ' AND (lower(username) LIKE %s OR lower(email) LIKE %s)'
            local pattern = '%' .. escape_like(search:lower()) .. '%'
            items = user_model.get_by_query(query, query_options, pattern, pattern)
            total = user_model.count_by_query(query, pattern, pattern)
        else
            items = user_model.get_by_query(query, query_options)
            total = user_model.count_by_query(query)
        end

        local ret = {
            offset = query_options.offset,
            count = #items,
            total = total,
            items = utils.make_array(),
        }
        for _, v in next, items do
            table_insert(ret.items, v:get_admin())
        end
        return ret
    end,
    {
        description = 'Get a list of users (admin only)',
        tags = { 'user' },
        parameters = { {
            name = 'offset',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The offset at which to begin listing users',
            required = false,
        }, {
            name = 'limit',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The maximum number of users to list',
            required = false,
        }, {
            name = 'status',
            schema = {
                type = 'string',
                enum = { 'all', 'pending', 'approved', 'unverified' },
            },
            ['in'] = 'query',
            description = 'Only list users in this state (default: all)',
            required = false,
        }, {
            name = 'search',
            schema = { type = 'string' },
            ['in'] = 'query',
            description = 'Only list users whose username or email contains this string',
            required = false,
        } },
        responses = {
            ['200'] = {
                description = 'Users listed successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'offset', 'count', 'total', 'items' },
                            properties = {
                                offset = {
                                    description = 'The offset at which the users were listed',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                count = {
                                    description = 'The number of users returned',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                total = {
                                    description = 'The total number of users',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                items = {
                                    type = 'array',
                                    items = { ['$ref'] = '#/components/schemas/user.admin' },
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
