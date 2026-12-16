local utils = require('foxcaves.utils')
local expiry_utils = require('foxcaves.expiry_utils')
local file_model = require('foxcaves.models.file')
local permissions = require('foxcaves.permissions')
local ngx = ngx

R.register_route(
    '/api/v1/files/{file}',
    'PATCH',
    R.make_route_opts({
        required_permissions = { 'file:can_edit' },
    }),
    function(route_vars)
        local file = file_model.get_by_id(route_vars.file)
        if not file then
            return utils.api_error('File not found', 404)
        end
        if not permissions.check(file) then
            return utils.api_error('You do not have permission to edit this file', 403)
        end

        local args = utils.get_post_args()

        if args.name and not file:set_name(args.name) then
            return utils.api_error('Invalid name')
        end

        expiry_utils.parse_expiry(args, file)

        file:save()

        if args.storage and ngx.ctx.user:is_admin() then
            file:migrate(args.storage)
        end

        return file:get_private()
    end,
    {
        description = 'Updates information about a file',
        tags = { 'file' },
        parameters = { {
            name = 'file',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The id of the file',
            required = true,
        } },
        requestBody = {
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        properties = {
                            name = {
                                type = 'string',
                                description = 'The new name of the file',
                            },
                            expires_at = {
                                type = 'string',
                                description = 'The new expiry of the file',
                            },
                            storage = {
                                type = 'string',
                                description = 'The new storage of the file (admin only)',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'File updated successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/file.private' },
                    },
                },
            },
        },
    }
)
