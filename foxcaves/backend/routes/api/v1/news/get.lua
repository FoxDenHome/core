local utils = require('foxcaves.utils')
local news_model = require('foxcaves.models.news')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/api/v1/news/{news}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local news = news_model.get_by_id(route_vars.news)
        if not news or not permissions.check(news) then
            return utils.api_error('News not found', 404)
        end
        return news:get_public()
    end,
    {
        description = 'Get information about a news item',
        tags = { 'news' },
        parameters = { {
            name = 'news',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The id of the news item',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'News item retrieved successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/news.public' },
                    },
                },
            },
        },
    }
)
