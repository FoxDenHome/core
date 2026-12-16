local utils = require('foxcaves.utils')
local file_model = require('foxcaves.models.file')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/files/{file}',
    'DELETE',
    R.make_route_opts({
        required_permissions = { 'file:can_edit' },
    }),
    function(route_vars)
        local file = file_model.get_by_id(route_vars.file)
        if not file then
            return utils.api_error('Not found', 404)
        end
        if not permissions.check(file) then
            return utils.api_error('You do not have permission to edit this file', 403)
        end
        file:delete()
        return file:get_private()
    end,
    {
        description = 'Deletes a file',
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
        responses = {
            ['200'] = {
                description = 'File deleted successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/file.private' },
                    },
                },
            },
        },
    }
)
