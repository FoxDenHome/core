local utils = require('foxcaves.utils')
local consts = require('foxcaves.consts')
local captcha = require('foxcaves.captcha')
local user_model = require('foxcaves.models.user')

R.register_route(
    '/api/v1/users',
    'POST',
    R.make_route_opts_anon(),
    function()
        local args = utils.get_post_args()

        local username = args.username or ''
        local email = args.email or ''
        local password = args.password or ''

        if args.agree_tos ~= true and args.agree_tos ~= 'true' then
            return utils.api_error('agree_tos required')
        end
        if username == '' then
            return utils.api_error('username required')
        end
        if email == '' then
            return utils.api_error('email required')
        end
        if password == '' then
            return utils.api_error('password required')
        end

        if not captcha.check('registration', args) then
            return captcha.error()
        end

        local user = user_model.new()

        local usernamecheck = user:set_username(username)
        if usernamecheck == consts.VALIDATION_STATE_INVALID then
            return utils.api_error('username invalid')
        elseif usernamecheck == consts.VALIDATION_STATE_TAKEN then
            return utils.api_error('username taken')
        end

        local emailcheck = user:set_email(email)
        if emailcheck == consts.VALIDATION_STATE_INVALID then
            return utils.api_error('email invalid')
        elseif emailcheck == consts.VALIDATION_STATE_TAKEN then
            return utils.api_error('email taken')
        end

        user:set_password(password)

        user:save()

        return user:get_private()
    end,
    {
        description = 'Create a new user (self-registration)',
        tags = { 'user' },
        requestBody = {
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        required = { 'username', 'email', 'password', 'agree_tos' },
                        properties = {
                            username = { type = 'string' },
                            email = {
                                type = 'string',
                                format = 'email',
                            },
                            password = {
                                type = 'string',
                                format = 'password',
                            },
                            agree_tos = {
                                type = 'boolean',
                                description = 'Must be true to agree to the Terms of Service',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'User created successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/user.private' },
                    },
                },
            },
        },
    }
)
