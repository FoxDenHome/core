local utils = require('foxcaves.utils')
local news_model = require('foxcaves.models.news')

R.register_route(
    '/api/v1/news/{news}',
    'DELETE',
    R.make_route_opts_admin(),
    function(route_vars)
        local news = news_model.get_by_id(route_vars.news)
        if not news then
            return utils.api_error('News not found', 404)
        end
        news:delete()
        return news:get_private()
    end,
    {
        description = 'Deletes a news item',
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
                description = 'News item deleted successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/news.private' },
                    },
                },
            },
        },
    }
)
