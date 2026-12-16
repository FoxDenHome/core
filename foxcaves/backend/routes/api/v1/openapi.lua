local next = next
local ngx = ngx
local table = table
local require = require
local ROUTE_TABLE = R.get_table()

local function describe_api()
    local config = require('foxcaves.config')
    local res = {
        openapi = '3.1.0',
        info = {
            title = 'foxCaves API',
            termsOfService = config.http.app_url .. '/legal/terms_of_service',
            version = '1.0.0',
            contact = {
                name = 'Administrator',
                email = config.admin_email,
            },
            license = {
                name = 'AGPL-3.0',
                url = 'https://www.gnu.org/licenses/agpl-3.0.en.html',
            },
        },
        tags = { {
            name = 'ws',
            description = 'WebSocket endpoints',
        }, {
            name = 'system',
            description = 'System endpoints',
        } },
        servers = { { url = config.http.app_url } },
        paths = {},
        components = {
            securitySchemes = {
                api_key = {
                    type = 'http',
                    scheme = 'basic',
                },
                cookie_auth = {
                    type = 'apiKey',
                    ['in'] = 'cookie',
                    name = 'session_id',
                },
            },
            schemas = {
                error = {
                    type = 'object',
                    required = { 'error' },
                    properties = {
                        error = { type = 'string' },
                    },
                },
            },
        },
    }

    for _, m in next, { 'user', 'file', 'link', 'news' } do
        local model = require('foxcaves.models.' .. m)
        res.components.schemas[m .. '.public'] = model.get_public_fields()
        res.components.schemas[m .. '.private'] = model.get_private_fields()
        if model.get_admin_fields then
            res.components.schemas[m .. '.admin'] = model.get_admin_fields()
        end
        table.insert(res.tags, { name = m })
    end

    for url, methods in next, ROUTE_TABLE do
        for method, route in next, methods do
            if route.descriptor then
                if not res.paths[url] then
                    res.paths[url] = {}
                end
                if not route.descriptor.responses.default then
                    route.descriptor.responses.default = {
                        description = 'Unexpected error',
                        content = {
                            ['application/json'] = {
                                schema = { ['$ref'] = '#/components/schemas/error' },
                            },
                        },
                    }
                end

                for _, resp in next, route.descriptor.responses do
                    resp.headers = resp.headers or {}
                    resp.headers['foxCaves-Route-ID'] = {
                        schema = {
                            type = 'string',
                            example = route.id,
                        },
                        description = 'The operationId of the matched route',
                        required = true,
                    }
                    resp.headers['foxCaves-Request-ID'] = {
                        schema = {
                            type = 'string',
                            format = 'uuid',
                        },
                        description = 'The unique id of the request',
                        required = true,
                    }
                end

                route.descriptor.security = {}
                if route.options.allow_guest then
                    table.insert(route.descriptor.security, {})
                end
                if route.options.check_login then
                    table.insert(route.descriptor.security, { cookie_auth = route.options.required_permissions or {} })
                    if not route.options.disable_api_key then
                        table.insert(route.descriptor.security, { api_key = route.options.required_permissions or {} })
                    end
                end
                route.descriptor.operationId = route.id
                res.paths[url][method:lower()] = route.descriptor
            end
        end
    end

    return res
end

local api_description_cache = nil
R.register_route(
    '/api/v1/openapi.json',
    'GET',
    R.make_route_opts_anon(),
    function()
        if not api_description_cache then
            local cjson = require('cjson')
            api_description_cache = cjson.encode(describe_api())
        end
        ngx.header['Content-Type'] = 'application/json'
        ngx.say(api_description_cache)
        ngx.eof()
    end,
    { disable = true }
)
