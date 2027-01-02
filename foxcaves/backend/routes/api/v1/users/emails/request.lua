local utils = require('foxcaves.utils')
local redis = require('foxcaves.redis')
local mail = require('foxcaves.mail')
local random = require('foxcaves.random')
local user_model = require('foxcaves.models.user')
local captcha = require('foxcaves.captcha')
local app_url = require('foxcaves.config').http.app_url
local ngx = ngx

R.register_route(
    '/api/v1/users/emails/request',
    'POST',
    R.make_route_opts_anon(),
    function()
        -- 48 hours
        local args = utils.get_post_args()

        local action = args.action or ''
        if action == '' then
            return utils.api_error('action required')
        end

        local username = args.username or ''
        if username == '' then
            return utils.api_error('username required')
        end

        local email = args.email or ''
        if email == '' then
            return utils.api_error('email required')
        end

        local user = user_model.get_by_username(username)
        if not user or (user.email:lower() ~= email:lower()) then
            return utils.api_error('User not found', 404)
        end

        local email_code = random.string(32)

        local email_body = 'You have recently requested to '
        local subject
        if action == 'activation' then
            email_body = email_body .. 'have your activation E-Mail resent. To activate your user account'
            subject = 'Activate your account'
            if not captcha.check('resend_activation', args) then
                return captcha.error()
            end
        elseif action == 'forgot_password' then
            email_body = email_body .. 'reset your password. To have a random password sent to you E-Mail'
            subject = 'Reset your password'
            if not captcha.check('forgot_password', args) then
                return captcha.error()
            end
        else
            return utils.api_error('action invalid')
        end
        email_body = email_body .. ' just click on the following link:\n' .. app_url .. '/email/code/' .. email_code

        local redis_inst = redis.get_shared()
        local redis_hkey = 'emailkeys:' .. email_code
        redis_inst:hmset(redis_hkey, 'user', user.id, 'action', action, 'ehash', ngx.sha1_bin(user.email:lower()))
        redis_inst:expire(redis_hkey, 172800)
        mail.send(user, subject, email_body)

        return { ok = true }
    end,
    {
        description = 'Request an email for actions like account activation or password reset.',
        tags = { 'user' },
        requestBody = {
            required = true,
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        required = { 'action', 'username', 'email' },
                        properties = {
                            action = {
                                type = 'string',
                                description = 'The action to perform, either "activation" or "forgot_password".',
                            },
                            username = {
                                type = 'string',
                                description = 'The username of the user requesting the email.',
                            },
                            email = {
                                type = 'string',
                                description = 'The email address associated with the user account.',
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
