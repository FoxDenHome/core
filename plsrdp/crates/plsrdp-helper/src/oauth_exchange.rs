//! plsrdp-oauth: redeems one OAuth authorization code and says who logged in.
//!
//! Started by a plsrdp-helper worker as an unprivileged user, so that no HTTP or TLS code
//! runs as root. One request on stdin, one answer on stdout, then it exits.
//!
//! The ID token comes straight from the token endpoint over verified TLS, which is what
//! vouches for it (OpenID Connect Core 3.1.3.7, item 6), so its signature is not checked.

use std::{
    io::{stdin, stdout},
    sync::Arc,
    time::{Duration, SystemTime, UNIX_EPOCH},
};

use anyhow::{Context, bail, ensure};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use plsrdp_ipc::{
    helper::MAX_FRAME,
    oauth::{ExchangeRequest, ExchangeResponse},
    read_frame_sync, write_frame_sync,
};
use serde::Deserialize;
use ureq::tls::{RootCerts, TlsConfig};

const TIMEOUT: Duration = Duration::from_secs(15);
/// Bound on the token endpoint's answer.
const MAX_BODY: u64 = 256 * 1024;

#[derive(Deserialize)]
struct TokenReply {
    id_token: String,
}

#[derive(Deserialize)]
struct TokenError {
    error: String,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum Audience {
    One(String),
    Many(Vec<String>),
}

#[derive(Deserialize)]
struct Claims {
    iss: String,
    aud: Audience,
    #[serde(default)]
    azp: Option<String>,
    exp: u64,
    #[serde(default)]
    nonce: Option<String>,
    preferred_username: String,
}

fn main() -> anyhow::Result<()> {
    // The worker waits for us: never outlive the request, whatever hangs.
    // SAFETY: alarm has no memory effects; SIGALRM's default action ends the process.
    unsafe { libc::alarm(30) };
    let request: ExchangeRequest = read_frame_sync(&mut stdin().lock(), MAX_FRAME)?.context("no request")?;
    let answer = exchange(&request);
    write_frame_sync(&mut stdout().lock(), &answer, MAX_FRAME)?;
    Ok(())
}

fn exchange(request: &ExchangeRequest) -> ExchangeResponse {
    let (status, body) = match redeem(request) {
        Ok(r) => r,
        Err(e) => {
            eprintln!("plsrdp-oauth: asking {} failed: {e:#}", request.token_url);
            return ExchangeResponse::Unavailable;
        }
    };
    match status {
        200 => {}
        400..=499 => {
            let error = serde_json::from_slice::<TokenError>(&body).map(|e| e.error);
            eprintln!("plsrdp-oauth: the provider refused the code: {status} {error:?}");
            return ExchangeResponse::Rejected;
        }
        _ => {
            eprintln!("plsrdp-oauth: the provider answered {status}");
            return ExchangeResponse::Unavailable;
        }
    }
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(u64::MAX, |d| d.as_secs());
    match username(&body, request, now) {
        Ok(name) => ExchangeResponse::User(name),
        Err(e) => {
            eprintln!("plsrdp-oauth: not accepting the provider's answer: {e:#}");
            ExchangeResponse::Rejected
        }
    }
}

/// POST the code to the token endpoint. Returns the HTTP status and the body.
fn redeem(request: &ExchangeRequest) -> anyhow::Result<(u16, Vec<u8>)> {
    let tls = TlsConfig::builder()
        .root_certs(RootCerts::PlatformVerifier)
        .unversioned_rustls_crypto_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .build();
    let agent = ureq::Agent::config_builder()
        .tls_config(tls)
        .https_only(true)
        .http_status_as_error(false)
        // The code goes to the configured endpoint and nowhere else.
        .max_redirects(0)
        .max_redirects_will_error(false)
        .proxy(None)
        .timeout_global(Some(TIMEOUT))
        .build()
        .new_agent();
    let mut response = agent
        .post(&request.token_url)
        .header("Accept", "application/json")
        .send_form([
            ("grant_type", "authorization_code"),
            ("code", request.code.0.as_str()),
            ("code_verifier", request.verifier.0.as_str()),
            ("client_id", request.client_id.as_str()),
            ("redirect_uri", request.redirect_uri.as_str()),
        ])?;
    let status = response.status().as_u16();
    let body = response.body_mut().with_config().limit(MAX_BODY).read_to_vec()?;
    Ok((status, body))
}

/// The user name in the token endpoint's answer, if its ID token is for this login.
fn username(body: &[u8], request: &ExchangeRequest, now: u64) -> anyhow::Result<String> {
    // Not serde's error: it can quote the body, which holds tokens.
    let Ok(TokenReply { id_token }) = serde_json::from_slice(body) else {
        bail!("no ID token");
    };
    let mut parts = id_token.split('.');
    let (Some(_), Some(payload), Some(_), None) = (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        bail!("the ID token is not a JWS");
    };
    let payload = URL_SAFE_NO_PAD.decode(payload).context("ID token")?;
    let claims: Claims = serde_json::from_slice(&payload).context("ID token claims")?;
    ensure!(claims.iss == request.issuer, "wrong issuer {:?}", claims.iss);
    let for_us = match &claims.aud {
        Audience::One(aud) => *aud == request.client_id,
        Audience::Many(auds) => {
            auds.contains(&request.client_id)
                && (auds.len() == 1 || claims.azp.as_deref() == Some(request.client_id.as_str()))
        }
    };
    ensure!(for_us, "the ID token is for another client");
    ensure!(claims.exp > now, "the ID token has expired");
    ensure!(
        claims.nonce.as_deref() == Some(request.nonce.as_str()),
        "wrong nonce"
    );
    Ok(claims.preferred_username)
}

#[cfg(test)]
mod tests {
    use plsrdp_ipc::helper::Secret;
    use serde_json::{Value, json};

    use super::*;

    const NOW: u64 = 1_000;

    fn request() -> ExchangeRequest {
        ExchangeRequest {
            issuer: "https://idp.example/plsrdp".into(),
            client_id: "plsrdp".into(),
            token_url: "https://idp.example/token".into(),
            redirect_uri: "https://desk.example/oauth/callback".into(),
            code: Secret("code".into()),
            verifier: Secret("verifier".into()),
            nonce: "nonce".into(),
        }
    }

    /// The outcome for good claims with `change` merged in (null removes a claim).
    fn with(change: Value) -> anyhow::Result<String> {
        let mut claims = json!({
            "iss": "https://idp.example/plsrdp", "aud": "plsrdp", "exp": NOW + 1,
            "nonce": "nonce", "preferred_username": "alice",
        });
        for (k, v) in change.as_object().unwrap() {
            claims[k] = v.clone();
        }
        claims.as_object_mut().unwrap().retain(|_, v| !v.is_null());
        let token = format!("e30.{}.sig", URL_SAFE_NO_PAD.encode(claims.to_string()));
        username(
            json!({ "id_token": token }).to_string().as_bytes(),
            &request(),
            NOW,
        )
    }

    #[test]
    fn accepts_a_token_for_this_login() {
        assert_eq!(with(json!({})).unwrap(), "alice");
        assert_eq!(with(json!({"aud": ["plsrdp"]})).unwrap(), "alice");
        assert_eq!(
            with(json!({"aud": ["x", "plsrdp"], "azp": "plsrdp"})).unwrap(),
            "alice"
        );
    }

    #[test]
    fn refuses_a_token_for_anything_else() {
        for change in [
            json!({"iss": "https://idp.example/other"}),
            json!({"aud": "other"}),
            json!({"aud": []}),
            json!({"aud": ["x", "plsrdp"]}),
            json!({"aud": ["x", "plsrdp"], "azp": "x"}),
            json!({"exp": NOW}),
            json!({"exp": null}),
            json!({"nonce": "other"}),
            json!({"nonce": null}),
            json!({"preferred_username": null}),
        ] {
            assert!(with(change.clone()).is_err(), "{change}");
        }
    }

    #[test]
    fn refuses_what_is_no_token_without_quoting_it() {
        for body in [
            "",
            "{}",
            r#"{"id_token": 5, "access_token": "s3cret"}"#,
            r#"{"id_token": "a.b"}"#,
        ] {
            let e = username(body.as_bytes(), &request(), NOW).unwrap_err();
            assert!(!format!("{e:#}").contains("s3cret"));
        }
    }
}
