local file_model = require('foxcaves.models.file')
local user_model = require('foxcaves.models.user')
local utils = require('foxcaves.utils')
local permissions = require('foxcaves.permissions')
local ngx = ngx
local next = next
local tonumber = tonumber
local table_insert = table.insert

R.register_route(
    '/api/v1/users/{user}/files',
    'GET',
    R.make_route_opts({
        required_permissions = { 'user:can_view_subresources' },
    }),
    function(route_vars)
        local user = user_model.get_by_id(route_vars.user)
        if not user then
            return utils.api_error('User not found', 404)
        end
        if not permissions.check(user) then
            return utils.api_error('You do not have permission to list files for this user', 403)
        end

        local query_options = {
            offset = tonumber(ngx.var.arg_offset or '0'),
            limit = tonumber(ngx.var.arg_limit or '0'),
        }
        local items = file_model.get_by_owner(user, query_options)

        local ret = {
            offset = query_options.offset,
            count = #items,
            total = file_model.count_by_owner(user),
            items = utils.make_array(),
        }
        for _, v in next, items do
            table_insert(ret.items, v:get_private())
        end
        return ret
    end,
    {
        description = 'Get a list of files of a user',
        tags = { 'user' },
        parameters = { {
            name = 'user',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The id of the user',
            required = true,
        }, {
            name = 'offset',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The offset at which to begin listing files',
            required = false,
        }, {
            name = 'limit',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The maximum number of files to list',
            required = false,
        } },
        responses = {
            ['200'] = {
                description = 'Files listed successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'offset', 'count', 'total', 'items' },
                            properties = {
                                offset = {
                                    description = 'The offset at which the files were listed',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                count = {
                                    description = 'The number of files returned',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                total = {
                                    description = 'The total number of files',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                items = {
                                    type = 'array',
                                    items = { ['$ref'] = '#/components/schemas/file.private' },
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
