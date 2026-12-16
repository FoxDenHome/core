local error = error

R.register_route(
    '/api/v1/system/traces',
    'POST',
    R.make_route_opts_admin(),
    function()
        error('test error <u>&escaping</u>')
    end,
    {
        description = 'Create a test error trace',
        tags = { 'system' },
        responses = {
            ['500'] = {
                description = 'Test error',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/error' },
                    },
                },
            },
        },
    }
)
