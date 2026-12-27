//! OAuth logins: who an authorization code is for, according to the provider.
//!
//! The helper has the code redeemed itself instead of believing plsrdpd, so a compromised
//! plsrdpd cannot name a user. Talking to the provider (TLS, HTTP, JSON) is done by
//! `plsrdp-oauth`, a process of its own that runs as an unprivileged user.

use std::{
    os::unix::process::CommandExt,
    process::{Command, Stdio},
};

use anyhow::{Context, bail};
use nix::unistd::User;
use plsrdp_ipc::{
    helper::{MAX_FRAME, Secret, valid_username},
    oauth::{ExchangeRequest, ExchangeResponse},
    read_frame_sync, write_frame_sync,
};

/// The provider and our client there. Without an issuer, OAuth logins are off.
#[derive(Debug, Clone, clap::Args)]
pub struct Settings {
    /// OpenID Connect issuer whose users may log in.
    #[arg(long = "oauth-issuer", env = "PLSRDP_OAUTH_ISSUER", requires_all = ["client_id", "token_url", "redirect_uri"])]
    issuer: Option<String>,
    /// Our (public) client at the provider.
    #[arg(long = "oauth-client-id", env = "PLSRDP_OAUTH_CLIENT_ID", default_value = "")]
    client_id: String,
    /// The provider's token endpoint.
    #[arg(long = "oauth-token-url", env = "PLSRDP_OAUTH_TOKEN_URL", default_value = "")]
    token_url: String,
    /// The redirect URI the login page uses.
    #[arg(
        long = "oauth-redirect-uri",
        env = "PLSRDP_OAUTH_REDIRECT_URI",
        default_value = ""
    )]
    redirect_uri: String,
    /// The user plsrdp-oauth runs as.
    #[arg(
        long = "oauth-user",
        env = "PLSRDP_OAUTH_USER",
        default_value = "plsrdp-oauth"
    )]
    user: String,
}

/// Redeem `code` at the provider. `None` when OAuth logins are off. A returned user name
/// has only been checked for its characters.
pub fn exchange(
    settings: &Settings,
    code: Secret,
    verifier: Secret,
    nonce: String,
) -> anyhow::Result<Option<ExchangeResponse>> {
    let Some(issuer) = &settings.issuer else {
        return Ok(None);
    };
    let user =
        User::from_name(&settings.user)?.with_context(|| format!("user {} does not exist", settings.user))?;
    if user.uid.is_root() {
        bail!("plsrdp-oauth must not run as root");
    }
    let exe = std::env::current_exe()
        .context("locating own executable")?
        .with_file_name("plsrdp-oauth");
    // As root, setting the uid also drops the supplementary groups.
    let mut child = Command::new(exe)
        .uid(user.uid.as_raw())
        .gid(user.gid.as_raw())
        .env_clear()
        .current_dir("/")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .context("starting plsrdp-oauth")?;
    let request = ExchangeRequest {
        issuer: issuer.clone(),
        client_id: settings.client_id.clone(),
        token_url: settings.token_url.clone(),
        redirect_uri: settings.redirect_uri.clone(),
        code,
        verifier,
        nonce,
    };
    let answer = (|| {
        let mut stdin = child.stdin.take().context("no stdin")?;
        write_frame_sync(&mut stdin, &request, MAX_FRAME)?;
        drop(stdin);
        let mut stdout = child.stdout.take().context("no stdout")?;
        read_frame_sync::<_, ExchangeResponse>(&mut stdout, MAX_FRAME)?.context("no answer")
    })();
    // It ends by itself (its requests and its whole run are time-limited).
    let status = child.wait().context("waiting for plsrdp-oauth")?;
    let answer = answer.with_context(|| format!("plsrdp-oauth ({status})"))?;
    Ok(Some(match answer {
        ExchangeResponse::User(name) if !valid_username(&name) => {
            crate::log!("the OAuth provider's user name {name:?} cannot be a user here");
            ExchangeResponse::Rejected
        }
        other => other,
    }))
}
