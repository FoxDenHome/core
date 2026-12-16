local utils = require('foxcaves.utils')
local user_model = require('foxcaves.models.user')
local mail = require('foxcaves.mail')
local ngx = ngx
local pcall = pcall

local user_param = {
    name = 'user',
    schema = {
        type = 'string',
        format = 'uuid',
    },
    ['in'] = 'path',
    description = 'The id of the user',
    required = true,
}

local admin_user_content = {
    ['application/json'] = {
        schema = { ['$ref'] = '#/components/schemas/user.admin' },
    },
}

R.register_route(
    '/api/v1/users/{user}/approve',
    'POST',
    R.make_route_opts_admin({ disable_api_key = true }),
    function(route_vars)
        local user = user_model.get_by_id(route_vars.user)
        if not user then
            return utils.api_error('User not found', 404)
        end

        if user.approved then
            return utils.api_error('User is already approved', 400)
        end

        user.approved = true

        user:save()

        -- The approval is already saved, so a failed notification must not fail the request
        local email = 'Your account has been approved by an administrator!'
        local ok, err = pcall(mail.send, user, 'Account approved', email)
        if not ok then
            ngx.log(ngx.WARN, 'Failed to send approval E-Mail: ', err)
        end

        return user:get_admin()
    end,
    {
        description = 'Approve a user account (admin only)',
        tags = { 'user' },
        parameters = { user_param },
        responses = {
            ['200'] = {
                description = 'User approved successfully',
                content = admin_user_content,
            },
        },
    }
)

R.register_route(
    '/api/v1/users/{user}/approve',
    'DELETE',
    R.make_route_opts_admin({ disable_api_key = true }),
    function(route_vars)
        local user = user_model.get_by_id(route_vars.user)
        if not user then
            return utils.api_error('User not found', 404)
        end

        if user.id == ngx.ctx.user.id then
            return utils.api_error('You can not revoke your own approval', 400)
        end

        if user:is_admin() then
            return utils.api_error('You can not revoke the approval of an admin', 400)
        end

        if not user.approved then
            return utils.api_error('User is not approved', 400)
        end

        user.approved = false

        user:save()

        return user:get_admin()
    end,
    {
        description = 'Revoke approval of a user account, preventing it from uploading files or creating links (admin only)',
        tags = { 'user' },
        parameters = { user_param },
        responses = {
            ['200'] = {
                description = 'User approval revoked successfully',
                content = admin_user_content,
            },
        },
    }
)
