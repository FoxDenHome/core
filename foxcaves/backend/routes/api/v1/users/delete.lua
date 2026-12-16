local utils = require('foxcaves.utils')
local user_model = require('foxcaves.models.user')
local link_model = require('foxcaves.models.link')
local file_model = require('foxcaves.models.file')
local ngx = ngx
local next = next

R.register_route(
    '/api/v1/users/{user}',
    'DELETE',
    R.make_route_opts({ disable_api_key = true }),
    function(route_vars)
        local user = user_model.get_by_id(route_vars.user)
        if not user then
            return utils.api_error('User not found', 404)
        end
        if not user:can_edit(ngx.ctx.user) then
            return utils.api_error('You do not have permission to edit this user', 403)
        end

        local args = utils.get_post_args()

        if not ngx.ctx.user:check_password(args.current_password) then
            return utils.api_error('current_password invalid', 403)
        end

        local links = link_model.get_by_owner(user, { all = true })
        local files = file_model.get_by_owner(user, { all = true })
        for _, link in next, links do
            link:delete()
        end
        for _, file in next, files do
            file:delete()
        end
        user:delete()

        return { ok = true }
    end,
    {
        description = 'Deletes a user account and all associated data.',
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
        requestBody = {
            required = true,
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        required = { 'current_password' },
                        properties = {
                            current_password = {
                                type = 'string',
                                format = 'password',
                                description = 'The current password of the logged in user.',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'Successful request',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'ok' },
                            properties = {
                                ok = {
                                    description = 'Always true',
                                    type = 'boolean',
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
