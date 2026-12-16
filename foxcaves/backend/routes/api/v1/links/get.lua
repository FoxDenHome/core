local utils = require('foxcaves.utils')
local link_model = require('foxcaves.models.link')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/links/{link}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local link = link_model.get_by_id(route_vars.link)
        if not link or not permissions.check(link) then
            return utils.api_error('Link not found', 404)
        end
        return link:get_public()
    end,
    {
        description = 'Get information about a link',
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
                description = 'Link retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/link.public' },
                    },
                },
            },
        },
    }
)
