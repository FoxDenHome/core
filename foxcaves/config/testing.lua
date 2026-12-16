local run_dir = os.getenv("FCV_RUN_DIR") or "/run/foxcaves"
local storage_root = os.getenv("FCV_STORAGE_ROOT") or "/var/lib/foxcaves"

return {
    redis = {
        host = "unix:" .. run_dir .. "/redis.sock",
    },
    mysql = {
        path = run_dir .. "/mysqld.sock",
        user = "foxcaves",
        database = "foxcaves",
        password = "foxcaves",
    },
    email = {
        host = "localhost",
        port = 25,
        from = "foxcaves@localhost",
        admin_email = "admin@localhost"
    },
    cookies = {
        path = "/",
        httponly = true,
        secure = false,
        samesite = "Strict"
    },
    files = {
        thumbnail_max_size = 50 * 1024 * 1024
    },
    app = {
        disable_email_confirmation = true,
        require_user_approval = false,
        expiry_check_period = 60 * 15, -- 15 minutes
        executor = "debug",
    },
    totp = {
        max_past = 1,
        max_future = 1,
        secret_bytes = 20,
        issuer = "foxCaves TESTING"
    },
    captcha = {
        registration = false,
        login = false,
        forgot_password = false,
        resend_activation = false,
        root_key = "Please change me!"
    },
    storage = {
        default = "fs",

        backends = {
            fs = {
                driver = "local",
                chunk_size = 8192,
                root_folder = storage_root .. "/storage"
            },
        },
    },
    http = {
        cdn_url = "http://cdn.foxcaves:8080",
        app_url = "http://app.foxcaves:8080",
        port = 8080,
        proxy_port = 8081,
        redirect_www = false,
        force_plaintext = true,
        upstream_ips = { "127.0.0.1" },
        auto_ssl = {
            ca = "letsencrypt-test"
        }
    }
}
