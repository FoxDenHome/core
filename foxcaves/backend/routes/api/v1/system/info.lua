local env = require('foxcaves.env')
local revision = require('foxcaves.revision')

R.register_route(
    '/api/v1/system/info',
    'GET',
    R.make_route_opts_anon(),
    function()
        return {
            environment = env,
            release = revision.hash,
        }
    end,
    {
        description = 'Get information about the system',
        tags = { 'system' },
        responses = {
            ['200'] = {
                description = 'System information retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            properties = {
                                environment = {
                                    type = 'object',
                                    properties = {
                                        name = {
                                            type = 'string',
                                            description = 'Environment name / type',
                                        },
                                        id = {
                                            type = 'number',
                                            format = 'int32',
                                            minimum = 0,
                                            description = 'Environment ID',
                                        },
                                        is_debug = {
                                            type = 'boolean',
                                            description = 'Whether debug mode is enabled',
                                        },
                                    },
                                },
                                release = {
                                    type = 'string',
                                    description = 'The currently deployed revision hash',
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
