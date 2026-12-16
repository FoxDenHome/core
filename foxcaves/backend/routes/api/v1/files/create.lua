local utils = require('foxcaves.utils')
local expiry_utils = require('foxcaves.expiry_utils')
local file_model = require('foxcaves.models.file')
local ngx = ngx
local tonumber = tonumber

R.register_route(
    '/api/v1/files',
    'POST',
    R.make_route_opts({
        required_permissions = { 'current_user:is_active' },
    }),
    function()
        local name = ngx.var.arg_name

        if not name then
            return utils.api_error('No name')
        end

        local user = ngx.ctx.user

        name = ngx.unescape_uri(name)

        local file = file_model.new()
        file:set_owner(user)
        if not file:set_name(name) then
            return utils.api_error('Invalid name')
        end

        local filesize = tonumber(ngx.req.get_headers()['Content-Length'])
        if filesize < 1 then
            return utils.api_error('Invalid Content-Length', 400)
        end
        if not user:has_free_storage_for(filesize) then
            return utils.api_error('Over quota', 402)
        end

        expiry_utils.parse_expiry(ngx.var, file, 'arg_')
        file.size = filesize

        if ngx.var.arg_storage and ngx.ctx.user:is_admin() then
            file.storage = ngx.var.arg_storage
        end

        file:save()
        file:upload_begin()

        local sock = ngx.req.socket()
        sock:settimeout(10000)
        local res = file:upload_from_callback(function(size)
            return sock:receive(size)
        end)

        if not res then
            file:upload_abort()
            file:delete()
            return utils.api_error('Upload failed', 500)
        end

        file:upload_finish()
        file:save('create')

        return file:get_private()
    end,
    {
        description = 'Uploads a file',
        tags = { 'file' },
        parameters = { {
            name = 'name',
            description = 'The name of the file',
            schema = { type = 'string' },
            ['in'] = 'query',
            required = true,
        }, {
            name = 'expires_at',
            description = 'The expiry of the file',
            schema = {
                type = 'string',
                format = 'date-time',
            },
            ['in'] = 'query',
            required = false,
        }, {
            name = 'storage',
            ['in'] = 'query',
            schema = { type = 'string' },
            description = 'The storage of the file (admin only)',
            required = false,
        } },
        requestBody = {
            description = 'The file data',
            required = true,
            content = {
                ['*/*'] = {},
            },
        },
        responses = {
            ['200'] = {
                description = 'File uploaded successfully',
                content = {
                    ['application/json'] = {
                        schema = { ['$ref'] = '#/components/schemas/file.private' },
                    },
                },
            },
        },
    }
)
