local csrf = require('foxcaves.csrf')

R.register_route(
    '/api/v1/system/csrf',
    'POST',
    R.make_route_opts_anon({ disable_csrf_checks = true }),
    function()
        return { csrf_token = csrf.set() }
    end,
    {
        description = 'Generate a CSRF token',
        tags = { 'system' },
        responses = {
            ['200'] = {
                description = 'CSRF token generated successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'csrf_token' },
                            properties = {
                                csrf_token = {
                                    description = 'The CSRF token',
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
