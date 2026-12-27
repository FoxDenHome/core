//! `POST /login` (user name and password) and `POST /login/oauth` (OAuth).

use std::{
    net::{IpAddr, SocketAddr},
    sync::Arc,
    time::Instant,
};

use axum::{
    Form, Json,
    extract::{ConnectInfo, State},
    http::{HeaderMap, StatusCode, Uri, header},
    response::{IntoResponse, Response},
};
use plsrdp_ipc::helper::{
    Credentials, HelperRequest, HelperResponse, MAX_DIMENSION, MIN_DIMENSION, Secret, valid_username,
};
use serde::{Deserialize, Serialize};

use crate::{
    AppState,
    tokens::{Grant, Issued, Password},
};

/// Logins (web and native) being checked by plsrdp-helper at once. Each one is a root
/// worker process running PAM; more are refused instead of queued.
pub const MAX_CONCURRENT_LOGINS: usize = 16;

#[derive(Deserialize)]
pub struct LoginForm {
    username: String,
    password: Secret,
    #[serde(default)]
    width: Option<String>,
    #[serde(default)]
    height: Option<String>,
}

/// What the page got back from the OAuth provider, and what it started the login with.
#[derive(Deserialize)]
pub struct OAuthForm {
    code: Secret,
    verifier: Secret,
    nonce: String,
    #[serde(default)]
    width: Option<String>,
    #[serde(default)]
    height: Option<String>,
}

/// What the page needs to send people to the OAuth provider.
#[derive(Debug, Clone, Serialize)]
pub struct OAuthPage {
    /// What the login button calls the provider.
    pub name: String,
    pub authorize_url: String,
    pub client_id: String,
    pub redirect_uri: String,
}

#[derive(Serialize)]
struct LoginOptions<'a> {
    oauth: Option<&'a OAuthPage>,
}

/// `GET /login/options`: the ways to log in besides a password.
pub async fn options(State(state): State<Arc<AppState>>) -> Response {
    Json(LoginOptions {
        oauth: state.oauth.as_ref(),
    })
    .into_response()
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case", tag = "status")]
enum LoginReply {
    Ok {
        session_id: String,
        /// The account name to log in to RDP with (canonical form from the form).
        username: String,
        /// One-time token for `/rdp`: the RDCleanPath `proxy_auth` and the RDP password.
        token: String,
        /// Whether the page should sync the clipboard.
        clipboard: bool,
        /// Whether the page should play the session's audio.
        audio: bool,
    },
    Error {
        error: &'static str,
        message: &'static str,
    },
}

fn error(code: StatusCode, error: &'static str, message: &'static str) -> Response {
    (code, Json(LoginReply::Error { error, message })).into_response()
}

/// Parse a dimension from the form; fall back to the default when missing or unparsable,
/// round down to even (codecs prefer it) and clamp to the allowed range.
fn dimension(v: Option<&str>, default: u16) -> u16 {
    let n = v
        .and_then(|s| s.trim().parse::<u32>().ok())
        .unwrap_or(default as u32);
    let n = n.clamp(MIN_DIMENSION as u32, MAX_DIMENSION as u32) as u16;
    n & !1
}

/// Why a login did not give a session.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LoginError {
    InvalidRequest,
    RateLimited,
    /// Too many logins are being checked at once.
    Busy,
    /// The helper could not be reached.
    Unavailable,
    /// A wrong password, an unknown user, or a user who may not log in here: clients are
    /// not told which, so plsrdp cannot be used to test passwords of excluded accounts.
    AuthFailed,
    /// The OAuth provider vouches for a user who may not log in here. Unlike with a
    /// password, saying so gives nothing away: they know who they logged in as.
    NotAllowed,
    AccountUnavailable,
    LocalSession,
    Internal,
}

/// A successful login: the session, and a one-time token to connect to it.
pub struct LoggedIn {
    pub session_id: String,
    pub username: String,
    pub token: String,
    /// The RDP password that goes with `token` (see [`Password`]).
    pub password: Secret,
}

/// Check the credentials with plsrdp-helper (which reuses or starts the session) and issue
/// a token for it. Rate limited per address and per user; shared by the web form and
/// native RDP clients.
pub async fn authenticate(
    state: &AppState,
    ip: IpAddr,
    credentials: Credentials,
    width: u16,
    height: u16,
    rdp_password: Password,
) -> Result<LoggedIn, LoginError> {
    let (credentials, username) = match credentials {
        Credentials::Password { username, password } => {
            let username = username.trim().to_string();
            if !valid_username(&username) || password.0.is_empty() {
                return Err(LoginError::InvalidRequest);
            }
            let name = username.clone();
            (Credentials::Password { username, password }, Some(name))
        }
        oauth @ Credentials::OAuth { .. } => (oauth, None),
    };
    let by_password = username.is_some();
    let user = username.as_deref().unwrap_or("(OAuth)");
    let Ok(_slot) = state.logins.try_acquire() else {
        tracing::warn!(%ip, user, "too many logins at once; refusing");
        return Err(LoginError::Busy);
    };
    // Counts as a failure until the helper says otherwise, so parallel guesses cannot
    // all get past the limit while PAM is still busy with the first ones.
    let Some(attempt) = state.limiter.begin(ip, username.as_deref(), Instant::now()) else {
        tracing::warn!(%ip, user, "login rate-limited");
        return Err(LoginError::RateLimited);
    };

    let req = HelperRequest::Login {
        credentials,
        rhost: ip.to_string(),
        width,
        height,
    };
    let resp = match crate::helper_client::call(&state.helper_socket, &req).await {
        Ok(r) => r,
        Err(e) => {
            tracing::error!("helper call failed: {e:#}");
            state.limiter.succeeded(attempt);
            return Err(LoginError::Unavailable);
        }
    };
    drop(req);

    // Only authentication failures stay counted.
    let failed = matches!(resp, HelperResponse::AuthFailed | HelperResponse::NotAllowed);
    if !failed {
        state.limiter.succeeded(attempt);
    }
    match resp {
        HelperResponse::Ok {
            session_id,
            uid,
            username,
        } => {
            tracing::info!(%ip, user = %username, uid, session = %session_id, "login succeeded");
            let Issued { token, password } = state.gateway.tokens.issue(
                Grant {
                    uid,
                    username: username.clone(),
                    session_id: session_id.clone(),
                },
                rdp_password,
                Instant::now(),
            );
            Ok(LoggedIn {
                session_id,
                username,
                token,
                password,
            })
        }
        HelperResponse::AuthFailed => {
            tracing::warn!(%ip, user, "login failed");
            Err(LoginError::AuthFailed)
        }
        HelperResponse::NotAllowed if !by_password => {
            tracing::warn!(%ip, "OAuth user not allowed to log in (plsrdp-helper's log says who)");
            Err(LoginError::NotAllowed)
        }
        HelperResponse::ProviderUnavailable => Err(LoginError::Unavailable),
        HelperResponse::NotAllowed => {
            // The password was right, but telling the client so would let it test passwords
            // of accounts that may not log in here (root, service accounts).
            tracing::warn!(%ip, user, "user not allowed to log in; reported as a failed login");
            Err(LoginError::AuthFailed)
        }
        HelperResponse::AccountUnavailable => Err(LoginError::AccountUnavailable),
        HelperResponse::LocalSessionConflict => Err(LoginError::LocalSession),
        HelperResponse::InvalidRequest => Err(LoginError::InvalidRequest),
        HelperResponse::InternalError => Err(LoginError::Internal),
    }
}

/// Whether a browser sent this request from another site. Such a request could only be
/// a page making the visitor's browser try logins against a plsrdp it can reach (on the
/// intranet, say) and the attacker cannot. Our own page posts from the same origin; non-browser
/// clients send neither header.
fn cross_site(headers: &HeaderMap, uri: &Uri) -> bool {
    // Every current browser sends Sec-Fetch-Site, and proxies do not rewrite it.
    if let Some(site) = headers.get("sec-fetch-site") {
        return site.as_bytes() != b"same-origin";
    }
    // Older browsers: Origin must be this server.
    let Some(origin) = headers.get(header::ORIGIN) else {
        return false;
    };
    let host = uri
        .authority()
        .map(|a| a.as_str())
        .or_else(|| headers.get(header::HOST).and_then(|h| h.to_str().ok()));
    match (origin.to_str().ok(), host) {
        (Some(origin), Some(host)) => {
            origin
                .strip_prefix("https://")
                .map(|o| o.eq_ignore_ascii_case(host))
                != Some(true)
        }
        _ => true,
    }
}

pub async fn login(
    State(state): State<Arc<AppState>>,
    ConnectInfo(peer): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    uri: Uri,
    Form(form): Form<LoginForm>,
) -> Response {
    let credentials = Credentials::Password {
        username: form.username,
        password: form.password,
    };
    let size = (form.width.as_deref(), form.height.as_deref());
    web_login(&state, peer, &headers, &uri, credentials, size).await
}

pub async fn oauth_login(
    State(state): State<Arc<AppState>>,
    ConnectInfo(peer): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    uri: Uri,
    Form(form): Form<OAuthForm>,
) -> Response {
    let credentials = Credentials::OAuth {
        code: form.code,
        verifier: form.verifier,
        nonce: form.nonce,
    };
    let size = (form.width.as_deref(), form.height.as_deref());
    web_login(&state, peer, &headers, &uri, credentials, size).await
}

/// Log the page in and answer it.
async fn web_login(
    state: &AppState,
    peer: SocketAddr,
    headers: &HeaderMap,
    uri: &Uri,
    credentials: Credentials,
    (width, height): (Option<&str>, Option<&str>),
) -> Response {
    let ip = peer.ip().to_canonical();
    if cross_site(headers, uri) {
        tracing::warn!(%ip, "refusing a cross-site login request");
        return error(
            StatusCode::FORBIDDEN,
            "cross_site",
            "Log in from this server's own page.",
        );
    }
    let auth_failed = match credentials {
        Credentials::Password { .. } => "Wrong username or password.",
        Credentials::OAuth { .. } => "The login was not accepted. Try again.",
    };
    let r = authenticate(
        state,
        ip,
        credentials,
        dimension(width, state.default_width),
        dimension(height, state.default_height),
        Password::SameAsToken,
    )
    .await;
    match r {
        Ok(LoggedIn {
            session_id,
            username,
            token,
            ..
        }) => {
            let reply = LoginReply::Ok {
                session_id,
                username,
                token,
                clipboard: state.clipboard,
                audio: state.audio,
            };
            // Tokens are credentials: never cache this response.
            (
                StatusCode::OK,
                [(axum::http::header::CACHE_CONTROL, "no-store")],
                Json(reply),
            )
                .into_response()
        }
        Err(LoginError::InvalidRequest) => error(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "Enter a username and password.",
        ),
        Err(LoginError::RateLimited) => error(
            StatusCode::TOO_MANY_REQUESTS,
            "rate_limited",
            "Too many failed attempts. Try again later.",
        ),
        Err(LoginError::Busy) => error(
            StatusCode::SERVICE_UNAVAILABLE,
            "busy",
            "Too many logins at once. Try again in a moment.",
        ),
        Err(LoginError::Unavailable) => error(
            StatusCode::SERVICE_UNAVAILABLE,
            "unavailable",
            "The login service is unavailable.",
        ),
        Err(LoginError::AuthFailed) => error(StatusCode::UNAUTHORIZED, "auth_failed", auth_failed),
        Err(LoginError::NotAllowed) => error(
            StatusCode::FORBIDDEN,
            "not_allowed",
            "This account may not log in to this computer.",
        ),
        Err(LoginError::AccountUnavailable) => error(
            StatusCode::FORBIDDEN,
            "account_unavailable",
            "This account is locked or expired.",
        ),
        Err(LoginError::LocalSession) => error(
            StatusCode::CONFLICT,
            "local_session",
            "This account is logged in at the computer. Log out there first.",
        ),
        Err(LoginError::Internal) => error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "internal",
            "Starting the session failed.",
        ),
    }
}

#[cfg(test)]
mod tests {
    use axum::http::HeaderValue;

    use super::{HeaderMap, Uri, cross_site, dimension};

    fn headers(pairs: &[(&'static str, &'static str)]) -> HeaderMap {
        let mut h = HeaderMap::new();
        for (k, v) in pairs {
            h.insert(*k, HeaderValue::from_static(v));
        }
        h
    }

    #[test]
    fn cross_site_requests_are_recognised() {
        let path: Uri = "/login".parse().unwrap();
        let h2: Uri = "https://desk.lan/login".parse().unwrap();
        // Non-browser clients send neither header.
        assert!(!cross_site(&headers(&[("host", "desk.lan")]), &path));
        // Sec-Fetch-Site decides when present.
        assert!(!cross_site(&headers(&[("sec-fetch-site", "same-origin")]), &path));
        for v in ["cross-site", "same-site", "none"] {
            let mut h = HeaderMap::new();
            h.insert("sec-fetch-site", HeaderValue::from_str(v).unwrap());
            assert!(cross_site(&h, &path), "{v}");
        }
        assert!(cross_site(
            &headers(&[
                ("sec-fetch-site", "cross-site"),
                ("origin", "https://desk.lan"),
                ("host", "desk.lan")
            ]),
            &path
        ));
        // Otherwise Origin must match the host (HTTP/1.1 Host or HTTP/2 authority).
        assert!(!cross_site(
            &headers(&[("origin", "https://desk.lan"), ("host", "desk.lan")]),
            &path
        ));
        assert!(!cross_site(
            &headers(&[("origin", "https://Desk.lan:8443"), ("host", "desk.lan:8443")]),
            &path
        ));
        assert!(!cross_site(&headers(&[("origin", "https://desk.lan")]), &h2));
        assert!(cross_site(
            &headers(&[("origin", "https://evil.example"), ("host", "desk.lan")]),
            &path
        ));
        assert!(cross_site(
            &headers(&[("origin", "http://desk.lan"), ("host", "desk.lan")]),
            &path
        ));
        assert!(cross_site(
            &headers(&[("origin", "null"), ("host", "desk.lan")]),
            &path
        ));
        assert!(
            cross_site(&headers(&[("origin", "https://desk.lan")]), &path),
            "no host to compare"
        );
    }

    #[test]
    fn dimensions() {
        assert_eq!(dimension(None, 1920), 1920);
        assert_eq!(dimension(Some("garbage"), 1024), 1024);
        assert_eq!(dimension(Some("1281"), 1024), 1280);
        assert_eq!(dimension(Some("10"), 1024), 200);
        assert_eq!(dimension(Some("99999"), 1024), 8192);
    }
}
