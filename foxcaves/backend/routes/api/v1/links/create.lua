local utils = require('foxcaves.utils')
local expiry_utils = require('foxcaves.expiry_utils')
local link_model = require('foxcaves.models.link')
local ngx = ngx

R.register_route(
    '/api/v1/links',
    'POST',
    R.make_route_opts({
        required_permissions = { 'current_user:is_active' },
    }),
    function()
        local link = link_model.new()
        link:set_owner(ngx.ctx.user)

        local args = utils.get_post_args()
        local target = args.target or ''

        if target == '' then
            return utils.api_error('No target')
        end

        if not link:set_target(target) then
            return utils.api_error('Invalid target')
        end

        expiry_utils.parse_expiry(args, link)

        link:save()

        return link:get_private()
    end,
    {
        description = 'Creates a link',
        tags = { 'link' },
        requestBody = {
            required = true,
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        properties = {
                            target = {
                                type = 'string',
                                description = 'The URL the link should point to',
                            },
                            expires_at = {
                                type = 'string',
                                description = 'The expiry of the link',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'Link created successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/link.private' },
                    },
                },
            },
        },
    }
)
