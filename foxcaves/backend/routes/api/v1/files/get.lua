local utils = require('foxcaves.utils')
local permissions = require('foxcaves.permissions')
local file_model = require('foxcaves.models.file')

R.register_route(
    '/api/v1/files/{file}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local file = file_model.get_by_id(route_vars.file)
        if not file or not permissions.check(file) then
            return utils.api_error('File not found', 404)
        end
        return file:get_public()
    end,
    {
        description = 'Get information about a file',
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
                description = 'File retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/file.public' },
                    },
                },
            },
        },
    }
)
