local random = require('foxcaves.random')
local hooks = require('foxcaves.hooks')

local function seed_lua_random()
    local seed_str = random.bytes(4)
    local seed = 0
    for i = 1, 4 do
        seed = 256 * seed + seed_str:byte(i)
    end
    if ngx.worker then
        seed = bit.bxor(ngx.now() * 1000 + ngx.worker.pid(), seed)
    end
    math.randomseed(seed)
end

hooks.register_global('ngx_init', seed_lua_random)
hooks.register_global('ngx_init_worker', seed_lua_random)

return {}
