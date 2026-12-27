//! Messages between a `plsrdp-helper` worker and the `plsrdp-oauth` process it starts to
//! redeem an authorization code (one frame each way, on its stdin and stdout).

use serde::{Deserialize, Serialize};

use crate::helper::Secret;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ExchangeRequest {
    pub issuer: String,
    pub client_id: String,
    pub token_url: String,
    pub redirect_uri: String,
    pub code: Secret,
    /// PKCE code verifier.
    pub verifier: Secret,
    /// What the ID token's `nonce` must be.
    pub nonce: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum ExchangeResponse {
    /// The provider says who logged in (`preferred_username`).
    User(String),
    /// The provider refused the code, or its ID token is not for this login.
    Rejected,
    /// The provider could not be asked.
    Unavailable,
}
