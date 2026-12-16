local utils = require('foxcaves.utils')
local user_model = require('foxcaves.models.user')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/users/byName/{user}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local user = user_model.get_by_username(route_vars.user)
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
            schema = { type = 'string' },
            ['in'] = 'path',
            description = 'The username of the user',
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
