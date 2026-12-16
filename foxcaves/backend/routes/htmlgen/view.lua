local file_model = require('foxcaves.models.file')
local user_model = require('foxcaves.models.user')
local htmlgen = require('foxcaves.htmlgen')
local permissions = require('foxcaves.permissions')

R.register_route(
    '/view/{file}',
    'GET',
    R.make_route_opts_anon(),
    function(route_vars)
        local file = file_model.get_by_id(route_vars.file)
        if not file then
            htmlgen.render_index_html()
            return
        end
        if not permissions.check(file) then
            htmlgen.render_index_html()
            return
        end

        local file_data = file:get_public()

        local owner = user_model.get_by_id(file_data.owner)

        htmlgen.render_index_html(
            'foxCaves file - ' .. file_data.name,
            'Viewing file ' .. file_data.name .. ' uploaded by ' .. owner.username,
            file_data.thumbnail_url
        )
    end,
    {
        description = 'Get HTML view of a single file (meta tag only render)',
        tags = { 'file' },
        parameters = { {
            name = 'file',
            schema = {
                type = 'string',
                format = 'uuid',
            },
            ['in'] = 'path',
            description = 'The ID of the file to view',
            required = true,
        } },
        responses = {
            ['200'] = {
                description = 'File view HTML retrieved successfully',
                content = {
                    ['text/html'] = {},
                },
            },
        },
    }
)
