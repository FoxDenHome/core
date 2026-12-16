local utils = require('foxcaves.utils')
local expiry_utils = require('foxcaves.expiry_utils')
local link_model = require('foxcaves.models.link')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/links/{link}',
    'PATCH',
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

        local args = utils.get_post_args()

        expiry_utils.parse_expiry(args, link)

        link:save()
        return link:get_private()
    end,
    {
        description = 'Updates information about a link',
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
        requestBody = {
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        properties = {
                            expires_at = {
                                type = 'string',
                                description = 'The new expiry of the link',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'Link updated successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/link.private' },
                    },
                },
            },
        },
    }
)
