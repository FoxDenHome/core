local captcha = require('foxcaves.captcha')

R.register_route(
    '/api/v1/system/captcha/{page}',
    'POST',
    R.make_route_opts_anon(),
    function(route_vars)
        return captcha.generate(route_vars.page)
    end,
    {
        description = 'Generate a CAPTCHA',
        tags = { 'system' },
        parameters = { {
            name = 'page',
            schema = { type = 'string' },
            ['in'] = 'path',
            description = 'The page for which to generate the CAPTCHA',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'CAPTCHA generated successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'time', 'id', 'token', 'image' },
                            properties = {
                                time = {
                                    description = 'The UNIX timestamp when the CAPTCHA was generated',
                                    type = 'number',
                                    format = 'int64',
                                },
                                id = {
                                    description = 'The ID of the generated CAPTCHA',
                                    type = 'string',
                                },
                                token = {
                                    description = 'The verification token for the CAPTCHA',
                                    type = 'string',
                                },
                                image = {
                                    description = 'The CAPTCHA image in base64 format',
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
