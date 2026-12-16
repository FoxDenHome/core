local utils = require('foxcaves.utils')
local user_model = require('foxcaves.models.user')
local permissions = require('foxcaves.permissions')
local ngx = ngx

local function convert_user_id(id)
    if id == 'self' then
        return ngx.ctx.user and ngx.ctx.user.id
    end
    return id
end

R.register_route(
    '/api/v1/users/{user}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local user = user_model.get_by_id(convert_user_id(route_vars.user))
        if not user or not permissions.check(user) then
            return utils.api_error('User not found', 404)
        end
        return user:get_public()
    end,
    {
        description = 'Get information about a user',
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
        } },
        responses = {
            ['200'] = {
                description = 'User retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/user.public' },
                    },
                },
            },
        },
    }
)

R.register_route(
    '/api/v1/users/{user}/details',
    'GET',
    R.make_route_opts({ disable_api_key = true }),
    function(route_vars)
        local user = user_model.get_by_id(convert_user_id(route_vars.user))
        if not user then
            return utils.api_error('User not found', 404)
        end
        if user.id ~= ngx.ctx.user.id then
            return utils.api_error("You do not have permission to view this user's details", 403)
        end
        return user:get_private()
    end,
    {
        description = 'Get detailed information about a user',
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
        } },
        responses = {
            ['200'] = {
                description = 'User retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/user.private' },
                    },
                },
            },
        },
    }
)
