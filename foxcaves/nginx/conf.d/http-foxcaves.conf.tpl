server {
    listen __HTTP_PORT__ default;
    listen [::]:__HTTP_PORT__ default;

    listen __HTTP_PROXY_PORT__ default proxy_protocol;
    listen [::]:__HTTP_PROXY_PORT__ default proxy_protocol;

    server_name _;
    include basics.conf;
    add_header Content-Security-Policy "default-src 'self'; frame-ancestors 'none'" always;

    location / {
        return 302 https://$host;
    }
}
