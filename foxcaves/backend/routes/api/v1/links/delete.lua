local utils = require('foxcaves.utils')
local link_model = require('foxcaves.models.link')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/links/{link}',
    'DELETE',
    R.make_route_opts({
        required_permissions = { 'link:can_edit' },
    }),
    function(route_vars)
        local link = link_model.get_by_id(route_vars.link)
        if not link then
            return utils.api_error('Link not found', 404)
        end
        if not permissions.check(link) then
            return utils.api_error('You do not have permission to edit this link', 403)
        end

        link:delete()
        return link:get_private()
    end,
    {
        description = 'Deletes a link',
        tags = { 'link' },
        parameters = { {
            name = 'link',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The id of the link',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'Link deleted successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/link.private' },
                    },
                },
            },
        },
    }
)
