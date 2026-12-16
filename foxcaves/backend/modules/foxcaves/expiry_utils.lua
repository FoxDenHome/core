local next = next

local M = {}
require('foxcaves.module_helper').setmodenv()

function M.parse_expiry(args, model, prefix)
    prefix = prefix or ''
    local expires_at = args[prefix .. 'expires_at']

    if expires_at then
        if expires_at == '' then
            model.expires_at = nil
        else
            model.expires_at = expires_at
        end
        return
    end
end

function M.delete_expired(model)
    local query = '(expires_at IS NOT NULL AND expires_at < now())'
    if model.expired_query then
        query = query .. ' OR (' .. model.expired_query .. ')'
    end
    local objects = model.get_by_query_raw(query)
    for _, obj in next, objects do
        obj:delete()
    end
    return objects
end

return M
