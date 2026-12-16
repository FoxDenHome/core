lua_code_cache on;

listen __HTTP_PORT__;
listen [::]:__HTTP_PORT__;

listen __HTTP_PROXY_PORT__ proxy_protocol;
listen [::]:__HTTP_PROXY_PORT__ proxy_protocol;
