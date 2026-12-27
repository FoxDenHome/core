use std::{net::SocketAddr, path::PathBuf, sync::Arc, time::Duration};

use anyhow::Context;
use axum::{
    Router,
    http::{HeaderName, HeaderValue, header},
    routing::{get, post},
};
use clap::Parser;
use tower_http::{
    services::{ServeDir, ServeFile},
    set_header::SetResponseHeaderLayer,
};

mod agents;
mod gateway;
mod helper_client;
mod login;
mod native;
mod ratelimit;
mod tls;
mod tokens;

/// How long a token from `POST /login` stays valid for opening the RDP connection.
const TOKEN_TTL: Duration = Duration::from_secs(60);
/// Bound on unredeemed tokens kept at once.
const MAX_LIVE_TOKENS: usize = 4096;

pub struct AppState {
    helper_socket: PathBuf,
    default_width: u16,
    default_height: u16,
    limiter: ratelimit::RateLimiter,
    /// Logins being checked at once (`login::MAX_CONCURRENT_LOGINS`).
    logins: tokio::sync::Semaphore,
    gateway: gateway::Gateway,
    /// The OAuth provider the page offers; plsrdp-helper has its own settings for it.
    oauth: Option<login::OAuthPage>,
    /// Whether sessions sync the clipboard (the agents get the same setting).
    clipboard: bool,
    /// Whether sessions play audio on the client (the agents get the same setting).
    audio: bool,
}

#[derive(Debug, Parser)]
#[command(version, about)]
struct Args {
    /// Address and port to listen on.
    #[arg(long, env = "PLSRDP_LISTEN", default_value = "0.0.0.0:443")]
    listen: SocketAddr,
    /// PEM certificate chain. Without it, a self-signed certificate is generated in the state directory.
    #[arg(long, env = "PLSRDP_TLS_CERT", requires = "tls_key")]
    tls_cert: Option<PathBuf>,
    /// PEM private key for --tls-cert.
    #[arg(long, env = "PLSRDP_TLS_KEY", requires = "tls_cert")]
    tls_key: Option<PathBuf>,
    /// Directory for persistent state such as the generated certificate.
    #[arg(long, env = "STATE_DIRECTORY", default_value = "/var/lib/plsrdp")]
    state_dir: PathBuf,
    /// Socket of plsrdp-helper.
    #[arg(long, env = "PLSRDP_HELPER_SOCKET", default_value = "/run/plsrdp-helper.sock")]
    helper_socket: PathBuf,
    /// Session width when the browser does not send one.
    #[arg(long, env = "PLSRDP_DEFAULT_WIDTH", default_value_t = 1920)]
    default_width: u16,
    /// Session height when the browser does not send one.
    #[arg(long, env = "PLSRDP_DEFAULT_HEIGHT", default_value_t = 1080)]
    default_height: u16,
    /// Directory with the web client (index.html, app.js, vendor/...).
    #[arg(long, env = "PLSRDP_WEB_DIR")]
    web_dir: PathBuf,
    /// Socket the session agents connect to (created by us).
    #[arg(long, env = "PLSRDP_AGENT_SOCKET", default_value = plsrdp_ipc::agent::DEFAULT_REGISTRY_SOCKET)]
    agent_socket: PathBuf,
    /// Let the web page use the clipboard (sessions sync it; set the agents to match).
    #[arg(long, env = "PLSRDP_CLIPBOARD", default_value_t = true, action = clap::ArgAction::Set)]
    clipboard: bool,
    /// Also accept native RDP clients here (TCP; they are redirected to their session).
    #[arg(long, env = "PLSRDP_RDP_LISTEN")]
    rdp_listen: Option<SocketAddr>,
    /// Let the web page play the sessions' audio (set the agents to match).
    #[arg(long, env = "PLSRDP_AUDIO", default_value_t = true, action = clap::ArgAction::Set)]
    audio: bool,
    /// Offer logging in with this OAuth client (set plsrdp-helper to match).
    #[arg(long, env = "PLSRDP_OAUTH_CLIENT_ID", requires_all = ["oauth_authorize_url", "oauth_redirect_uri"])]
    oauth_client_id: Option<String>,
    /// The OAuth provider's authorization endpoint.
    #[arg(long, env = "PLSRDP_OAUTH_AUTHORIZE_URL", default_value = "")]
    oauth_authorize_url: String,
    /// This server's /oauth/callback, as registered with the OAuth provider.
    #[arg(long, env = "PLSRDP_OAUTH_REDIRECT_URI", default_value = "")]
    oauth_redirect_uri: String,
    /// What the page calls the OAuth provider.
    #[arg(long, env = "PLSRDP_OAUTH_NAME", default_value = "OAuth")]
    oauth_name: String,
}

/// Same-origin only. The web client needs `'wasm-unsafe-eval'` for its inlined WASM, which
/// it loads through a `data:` URL (`connect-src data:`). Its web component sets inline
/// styles, and remote cursors are `data:` images.
const CSP: &str = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; \
    style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' data:; \
    base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

/// Sent only with a configured certificate: with the self-signed one, browsers would no
/// longer let users accept the certificate warning.
const HSTS: &str = "max-age=31536000";

fn app(state: Arc<AppState>, web_dir: &std::path::Path, hsts: bool) -> Router {
    let headers = [
        (header::CONTENT_SECURITY_POLICY, CSP),
        (header::X_CONTENT_TYPE_OPTIONS, "nosniff"),
        (header::REFERRER_POLICY, "no-referrer"),
        (
            HeaderName::from_static("cross-origin-opener-policy"),
            "same-origin",
        ),
        // The web component probes the clipboard on load, which makes browsers prompt;
        // without clipboard sync, deny it without asking.
        (
            HeaderName::from_static("permissions-policy"),
            if state.clipboard {
                "clipboard-read=(self), clipboard-write=(self), camera=(), microphone=(), geolocation=()"
            } else {
                "clipboard-read=(), clipboard-write=(), camera=(), microphone=(), geolocation=()"
            },
        ),
    ];
    let mut router = Router::new()
        .route("/login", post(login::login))
        .route("/login/options", get(login::options))
        .route("/rdp", get(gateway::handler))
        .route("/healthz", get(|| async { "ok" }))
        // Static files; index.html for "/". The Nix package ships .gz next to large files.
        .fallback_service(ServeDir::new(web_dir).precompressed_gzip());
    if state.oauth.is_some() {
        router = router
            .route("/login/oauth", post(login::oauth_login))
            // The provider sends the browser back here; the page takes it from there.
            .route_service("/oauth/callback", ServeFile::new(web_dir.join("index.html")));
    }
    let mut router = router.with_state(state);
    for (name, value) in headers {
        router = router.layer(SetResponseHeaderLayer::if_not_present(
            name,
            HeaderValue::from_static(value),
        ));
    }
    if hsts {
        router = router.layer(SetResponseHeaderLayer::if_not_present(
            header::STRICT_TRANSPORT_SECURITY,
            HeaderValue::from_static(HSTS),
        ));
    }
    router.layer(SetResponseHeaderLayer::if_not_present(
        header::CACHE_CONTROL,
        HeaderValue::from_static("no-cache"),
    ))
}

#[tokio::main]
async fn main() -> anyhow::Result<()> {
    tracing_subscriber::fmt()
        // Plain text in the journal, so log lines can be grepped.
        .with_ansi(std::io::IsTerminal::is_terminal(&std::io::stdout()))
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .init();
    let args = Args::parse();

    rustls::crypto::aws_lc_rs::default_provider()
        .install_default()
        .map_err(|_| anyhow::anyhow!("a rustls crypto provider was already installed"))?;

    let configured_cert = args.tls_cert.is_some();
    let (cert, key) = match (&args.tls_cert, &args.tls_key) {
        (Some(c), Some(k)) => (c.clone(), k.clone()),
        _ => tls::ensure_self_signed(&args.state_dir).context("preparing self-signed certificate")?,
    };
    let config = axum_server::tls_rustls::RustlsConfig::from_pem_file(&cert, &key)
        .await
        .with_context(|| format!("loading TLS certificate {}", cert.display()))?;

    let cert_der = tls::leaf_der(&cert)?;

    let agents = Arc::new(agents::Registry::default());
    let state = Arc::new(AppState {
        helper_socket: args.helper_socket.clone(),
        default_width: args.default_width,
        default_height: args.default_height,
        clipboard: args.clipboard,
        audio: args.audio,
        oauth: args.oauth_client_id.map(|client_id| login::OAuthPage {
            name: args.oauth_name,
            authorize_url: args.oauth_authorize_url,
            client_id,
            redirect_uri: args.oauth_redirect_uri,
        }),
        limiter: ratelimit::RateLimiter::new(ratelimit::Limits::default()),
        logins: tokio::sync::Semaphore::new(login::MAX_CONCURRENT_LOGINS),
        gateway: gateway::Gateway {
            tokens: Arc::new(tokens::TokenStore::new(TOKEN_TTL, MAX_LIVE_TOKENS)),
            agents: agents.clone(),
            cert_der,
        },
    });

    let agent_socket = args.agent_socket.clone();
    tokio::spawn(async move {
        if let Err(e) = agents.serve(&agent_socket).await {
            tracing::error!("agent registry failed: {e:#}");
            std::process::exit(1);
        }
    });

    if let Some(addr) = args.rdp_listen {
        let listener = native::listen(addr).await?;
        let native = Arc::new(native::Native::new(state.clone(), config.get_inner()));
        tracing::info!(listen = %addr, "accepting native RDP clients");
        tokio::spawn(async move {
            if let Err(e) = native.serve(listener).await {
                tracing::error!("native RDP listener failed: {e:#}");
                std::process::exit(1);
            }
        });
    }

    tracing::info!(listen = %args.listen, cert = %cert.display(), "plsrdpd listening");
    axum_server::bind_rustls(args.listen, config)
        .serve(app(state, &args.web_dir, configured_cert).into_make_service_with_connect_info::<SocketAddr>())
        .await
        .context("server error")
}

#[cfg(test)]
mod tests {
    use axum::{body::Body, http::Request};
    use tower::ServiceExt;

    use super::*;

    fn state() -> Arc<AppState> {
        state_with(false)
    }

    fn state_with(clipboard: bool) -> Arc<AppState> {
        state_for(clipboard, None)
    }

    fn state_for(clipboard: bool, oauth: Option<login::OAuthPage>) -> Arc<AppState> {
        Arc::new(AppState {
            helper_socket: "/nonexistent".into(),
            default_width: 1024,
            default_height: 768,
            clipboard,
            audio: false,
            oauth,
            limiter: ratelimit::RateLimiter::new(ratelimit::Limits::default()),
            logins: tokio::sync::Semaphore::new(login::MAX_CONCURRENT_LOGINS),
            gateway: gateway::Gateway {
                tokens: Arc::new(tokens::TokenStore::new(TOKEN_TTL, 4)),
                agents: Arc::new(agents::Registry::default()),
                cert_der: Vec::new(),
            },
        })
    }

    #[tokio::test]
    async fn clipboard_permission_follows_the_setting() {
        let dir = std::env::temp_dir().join(format!("plsrdp-web-clip-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("index.html"), "x").unwrap();
        for (on, want) in [(true, "clipboard-read=(self)"), (false, "clipboard-read=()")] {
            let r = app(state_with(on), &dir, false)
                .oneshot(Request::get("/").body(Body::empty()).unwrap())
                .await
                .unwrap();
            let pp = r.headers()["permissions-policy"].to_str().unwrap();
            assert!(pp.contains(want) && pp.contains("camera=()"), "{on}: {pp}");
        }
    }

    #[tokio::test]
    async fn oauth_only_when_configured() {
        let dir = std::env::temp_dir().join(format!("plsrdp-web-oauth-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("index.html"), "the page").unwrap();
        let page = login::OAuthPage {
            name: "Example".into(),
            authorize_url: "https://idp.example/authorize".into(),
            client_id: "plsrdp".into(),
            redirect_uri: "https://desk.example/oauth/callback".into(),
        };
        for (oauth, status) in [(None, 404), (Some(page), 200)] {
            let on = oauth.is_some();
            let app = app(state_for(false, oauth), &dir, false);
            let get = |path: &str| Request::get(path).body(Body::empty()).unwrap();
            let r = app
                .clone()
                .oneshot(get("/oauth/callback?code=x&state=y"))
                .await
                .unwrap();
            assert_eq!(r.status(), status);
            assert!(r.headers().contains_key(header::CONTENT_SECURITY_POLICY));
            let r = app.oneshot(get("/login/options")).await.unwrap();
            let body = axum::body::to_bytes(r.into_body(), 4096).await.unwrap();
            assert_eq!(String::from_utf8_lossy(&body).contains("idp.example"), on);
        }
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn hsts_only_with_a_configured_certificate() {
        let dir = std::env::temp_dir().join(format!("plsrdp-web-hsts-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("index.html"), "x").unwrap();
        let r = app(state(), &dir, true)
            .oneshot(Request::get("/").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(r.headers()[header::STRICT_TRANSPORT_SECURITY], HSTS);
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn cross_site_logins_are_refused() {
        let dir = std::env::temp_dir().join(format!("plsrdp-web-xsite-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let r = app(state(), &dir, false)
            .oneshot(
                Request::post("/login")
                    .header("sec-fetch-site", "cross-site")
                    .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                    .extension(axum::extract::ConnectInfo(SocketAddr::from(([192, 0, 2, 1], 1))))
                    .body(Body::from("username=alice&password=pw"))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(r.status(), 403);
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn serves_the_web_client_with_security_headers() {
        let dir = std::env::temp_dir().join(format!("plsrdp-web-test-{}", std::process::id()));
        std::fs::create_dir_all(dir.join("vendor")).unwrap();
        std::fs::write(dir.join("index.html"), "<!DOCTYPE html>hi").unwrap();
        std::fs::write(dir.join("vendor/x.js"), "export {}").unwrap();
        let app = app(state(), &dir, false);

        let r = app
            .clone()
            .oneshot(Request::get("/").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(r.status(), 200);
        assert!(
            r.headers()[header::CONTENT_TYPE]
                .to_str()
                .unwrap()
                .starts_with("text/html")
        );
        let csp = r.headers()[header::CONTENT_SECURITY_POLICY].to_str().unwrap();
        assert!(
            csp.contains("'wasm-unsafe-eval'") && csp.contains("frame-ancestors 'none'"),
            "{csp}"
        );
        assert_eq!(r.headers()[header::X_CONTENT_TYPE_OPTIONS], "nosniff");
        assert!(
            !r.headers().contains_key(header::STRICT_TRANSPORT_SECURITY),
            "no HSTS with the self-signed certificate"
        );
        assert!(
            r.headers()["permissions-policy"]
                .to_str()
                .unwrap()
                .contains("clipboard-read=()")
        );

        let r = app
            .clone()
            .oneshot(Request::get("/vendor/x.js").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(r.status(), 200);
        assert!(
            r.headers()[header::CONTENT_TYPE]
                .to_str()
                .unwrap()
                .contains("javascript")
        );

        for path in ["/nope", "/../etc/passwd", "/vendor/../../etc/passwd"] {
            let r = app
                .clone()
                .oneshot(Request::get(path).body(Body::empty()).unwrap())
                .await
                .unwrap();
            assert_eq!(r.status(), 404, "{path}");
        }
        let r = app
            .oneshot(Request::get("/healthz").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(r.status(), 200);
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
