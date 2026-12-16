local ngx = ngx
local next = next

local M = {}
require('foxcaves.module_helper').setmodenv()

local function subject_predicate_global(subject_str)
    return subject_str == 'current_user'
end

local function subject_predicate_local(subject_str)
    return not subject_predicate_global(subject_str)
end

function M.check(subject, is_global_check)
    local perms = ngx.ctx.route_opts.required_permissions
    if not perms or #perms == 0 then
        return true
    end

    local predicate = subject_predicate_local
    if is_global_check then
        predicate = subject_predicate_global
    end

    if not subject then
        return false
    end

    for _, perm in next, perms do
        local subject_str, func_str = perm:match('^(.-):(.+)$')

        if predicate(subject_str) then
            local func = subject[func_str]
            if not func then
                ngx.log(ngx.ERR, 'Permission check function not found: ' .. func_str)
                return false
            end
            if not func(subject, ngx.ctx.user) then
                return false
            end
        end
    end

    return true
end

return M
