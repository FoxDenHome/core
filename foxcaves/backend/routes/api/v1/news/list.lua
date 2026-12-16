local news_model = require('foxcaves.models.news')
local utils = require('foxcaves.utils')
local ngx = ngx
local next = next
local tonumber = tonumber
local table_insert = table.insert

R.register_route(
    '/api/v1/news',
    'GET',
    R.make_route_opts_anon(),
    function()
        local query_options = {
            offset = tonumber(ngx.var.arg_offset or '0'),
            limit = tonumber(ngx.var.arg_limit or '0'),
        }

        local query = '1 = 1'

        local items = news_model.get_by_query(query, query_options)

        local ret = {
            offset = query_options.offset,
            count = #items,
            total = news_model.count_by_query(query),
            items = utils.make_array(),
        }
        for _, v in next, items do
            table_insert(ret.items, v:get_public())
        end
        return ret
    end,
    {
        description = 'Get a list of news items',
        tags = { 'news' },
        parameters = { {
            name = 'offset',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The offset at which to begin listing news items',
            required = false,
        }, {
            name = 'limit',
            schema = {
                type = 'number',
                format = 'int64',
                minimum = 0,
            },
            ['in'] = 'query',
            description = 'The maximum number of news items to list',
            required = false,
        } },
        responses = {
            ['200'] = {
                description = 'News items listed successfully',
                content = {
                    ['application/json'] = {
                        schema = {
                            type = 'object',
                            required = { 'offset', 'count', 'total', 'items' },
                            properties = {
                                offset = {
                                    description = 'The offset at which the news items were listed',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                count = {
                                    description = 'The number of news items returned',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                total = {
                                    description = 'The total number of news items',
                                    type = 'number',
                                    format = 'int64',
                                    minimum = 0,
                                },
                                items = {
                                    type = 'array',
                                    items = { ['$ref'] = '#/components/schemas/news.public' },
                                },
                            },
                        },
                    },
                },
            },
        },
    }
)
