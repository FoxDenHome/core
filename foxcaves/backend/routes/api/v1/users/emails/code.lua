local utils = require('foxcaves.utils')
local redis = require('foxcaves.redis')
local config = require('foxcaves.config')
local mail = require('foxcaves.mail')
local random = require('foxcaves.random')
local user_model = require('foxcaves.models.user')
local app_url = require('foxcaves.config').http.app_url
local ngx = ngx

local function invalid_code()
    return utils.api_error('code invalid')
end

R.register_route(
    '/api/v1/users/emails/code',
    'POST',
    R.make_route_opts_anon(),
    function()
        local args = utils.get_post_args()

        local code = args.code or ''
        if code == '' then
            return utils.api_error('code required')
        end

        local redis_inst = redis.get_shared()
        local redis_hkey = 'emailkeys:' .. ngx.unescape_uri(args.code)
        local res = redis_inst:hmget(redis_hkey, 'user', 'action', 'ehash')
        redis_inst:del(redis_hkey)
        if utils.is_falsy_or_null(res) then
            return invalid_code()
        end

        local userid = res[1]
        local action = res[2]
        local emailhash = res[3]
        if utils.is_falsy_or_null(userid) or utils.is_falsy_or_null(action) or utils.is_falsy_or_null(emailhash) then
            return invalid_code()
        end

        local user = user_model.get_by_id(userid)
        if not user then
            return utils.api_error('Bad user')
        end

        if emailhash ~= ngx.sha1_bin(user.email:lower()) then
            return utils.api_error('Code invalidated by E-Mail change')
        end

        if action == 'activation' and not user.email_valid then
            user.email_valid = true
            if config.app.require_user_approval and not user.approved then
                local email =
                    'New user ' .. user.username .. ' (ID ' .. user.id .. ') has registered and is waiting for approval.' .. '\nReview pending users at: ' .. app_url .. '/admin/users'
                mail.admin_send('Approval queue: ' .. user.username, email)
            end
            user:save()
        elseif action == 'forgot_password' then
            local newPassword = random.string(16)

            user:set_password(newPassword)
            user:make_new_security_version()
            user:save()

            local email =
                'Here is your new password:\n' .. newPassword .. '\nPlease log in at ' .. app_url .. '/login and change it as soon as possible.'
            mail.send(user, 'New password', email)
        end

        return { action = action }
    end,
    {
        description = 'Endpoint to process email codes for actions like activation and password reset.',
        tags = { 'user' },
        requestBody = {
            required = true,
            content = {
                ['application/json'] = {
                    schema = {
                        type = 'object',
                        properties = {
                            code = {
                                type = 'string',
                                description = 'The email code received by the user.',
                            },
                        },
                    },
                },
            },
        },
        responses = {
            ['200'] = {
                description = 'Successful processing of the email code',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'action' },
                            properties = {
                                action = {
                                    description = 'The action performed',
                                    type = 'string',
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
