local cjson = require('cjson')
local config_raw = require('foxcaves.config')
local revision = require('foxcaves.revision')
local ngx = ngx

local config = {
    captcha = {
        registration = false,
        login = false,
        forgot_password = false,
        resend_activation = false,
    },
    totp = {
        secret_bytes = config_raw.totp.secret_bytes or 20,
        issuer = config_raw.totp.issuer or 'foxCaves UNKNOWN',
    },
    urls = {
        app = config_raw.http.app_url,
        cdn = config_raw.http.cdn_url,
    },
    backend_revision = revision.hash,
    admin_email = config_raw.email.admin_email,
}

for key, _ in pairs(config.captcha) do
    local value = config_raw.captcha[key]
    if value ~= nil then
        config.captcha[key] = value
    end
end

R.register_route(
    '/api/v1/system/client_config',
    'GET',
    R.make_route_opts_anon(),
    function()
        return config
    end,
    {
        description = 'Get client configuration as JSON',
        tags = { 'system' },
        responses = {
            ['200'] = {
                description = 'Client configuration',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'captcha', 'totp', 'urls', 'backend_revision', 'admin_email' },
                            properties = {
                                captcha = {
                                    type = 'object',
                                    required = { 'registration', 'login', 'forgot_password', 'resend_activation' },
                                    properties = {
                                        registration = { type = 'boolean' },
                                        login = { type = 'boolean' },
                                        forgot_password = { type = 'boolean' },
                                        resend_activation = { type = 'boolean' },
                                    },
                                },
                                totp = {
                                    type = 'object',
                                    required = { 'secret_bytes', 'issuer' },
                                    properties = {
                                        secret_bytes = {
                                            type = 'number',
                                            format = 'int32',
                                        },
                                        issuer = { type = 'string' },
                                    },
                                },
                                urls = {
                                    type = 'object',
                                    required = { 'app', 'cdn' },
                                    properties = {
                                        app = {
                                            type = 'string',
                                            format = 'uri',
                                        },
                                        cdn = {
                                            type = 'string',
                                            format = 'uri',
                                        },
                                    },
                                },
                                backend_revision = { type = 'string' },
                                admin_email = {
                                    type = 'string',
                                    format = 'email',
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)

R.register_route(
    '/api/v1/system/client_config.js',
    'GET',
    R.make_route_opts_anon(),
    function()
        ngx.header['Content-Type'] = 'text/javascript'
        ngx.say('"use strict";\nglobalThis.FOXCAVES_CONFIG = ' .. cjson.encode(config) .. ';')
        ngx.eof()
    end,
    {
        description = 'Get client configuration as JavaScript',
        tags = { 'system' },
        responses = {
            ['200'] = {
                description = 'Client configuration JavaScript file',
                content = {
                    ['text/javascript'] = {},
                },
            },
        },
    }
)
