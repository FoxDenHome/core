//! Native RDP clients on TCP (`services.plsrdp.rdp`), by server redirection.
//!
//! The session's agent can only take a connection from its first byte, but which session a
//! native client wants is only known once it has sent its credentials, deep inside the
//! connection. So, as gnome-remote-desktop does, every client connects twice:
//!
//! 1. **Login.** No routing token in the X.224 Connection Request. We run the server side
//!    ourselves (IronRDP's acceptor, TLS with our certificate) until the client has sent its
//!    Client Info PDU, authenticate the user name and password from it like the web form
//!    (PAM via plsrdp-helper, the same rate limits), and instead of the Demand Active PDU
//!    send a Server Redirection PDU: reconnect here, with a one-time token as the routing
//!    token (`Cookie: msts=<token>`) and a separate one-time password. Failures get a Set
//!    Error Info PDU. The routing token is sent unencrypted (X.224 comes before TLS), so it
//!    must not be enough to log in: the password only ever travels inside TLS.
//! 2. **Session.** The X.224 request carries the routing token. It is redeemed like a
//!    browser's token, and the connection goes to the user's agent as for `/rdp`: we forward
//!    the X.224 request and the agent's confirm, then terminate TLS (the agent has no access
//!    to our key) and relay the plain RDP inside to the agent.
//!
//! CredSSP (NLA) is never offered: it would need the user's password hash, and PAM only
//! checks passwords. Clients must allow TLS security and send the password themselves.

use std::{
    net::{IpAddr, SocketAddr},
    sync::Arc,
    time::Duration,
};

use anyhow::{Context, bail};
use bytes::BytesMut;
use ironrdp_acceptor::{Acceptor, AcceptorState, BeginResult, DesktopSize};
use ironrdp_async::{Framed, FramedWrite as _};
use ironrdp_connector::Sequence as _;
use ironrdp_core::WriteBuf;
use ironrdp_pdu::{
    mcs, nego,
    rdp::{
        ClientInfoPdu,
        server_error_info::{ErrorInfo, ProtocolIndependentCode, ServerSetErrorInfoPdu},
    },
    x224::X224,
};
use ironrdp_tokio::TokioStream;
use plsrdp_ipc::{
    agent::Secret,
    helper::Credentials,
    helper::{MAX_DIMENSION, MIN_DIMENSION},
};
use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWriteExt},
    net::{TcpListener, TcpStream, UnixStream},
    sync::Semaphore,
};
use tokio_rustls::TlsAcceptor;

use crate::{
    AppState,
    login::{LoggedIn, LoginError},
    tokens::Password,
};

/// An X.224 Connection Request is a few dozen bytes; Windows' routing tokens are short.
const MAX_REQUEST: usize = 4096;
/// The client must say who it is this quickly (X.224, TLS, MCS, Client Info).
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(30);
/// Clients in the login phase at once; more are dropped.
const MAX_LOGINS: usize = 64;
/// Connections at once, sessions included; more are dropped.
const MAX_CONNECTIONS: usize = 512;
/// As for the gateway: a session that is still starting gets this long to register.
const AGENT_WAIT: Duration = Duration::from_secs(60);
const CONFIRM_TIMEOUT: Duration = Duration::from_secs(30);

/// MCS channel IDs ironrdp-acceptor 0.10 always assigns (`USER_CHANNEL_ID`, `IO_CHANNEL_ID`).
const USER_CHANNEL_ID: u16 = 1002;
const IO_CHANNEL_ID: u16 = 1003;

/// MS-RDPBCGR 2.2.13.1: redirection flags.
const LB_LOAD_BALANCE_INFO: u32 = 0x0000_0002;
const LB_USERNAME: u32 = 0x0000_0004;
const LB_PASSWORD: u32 = 0x0000_0010;
const SEC_REDIRECTION_PKT: u16 = 0x0400;
const PDUTYPE_SERVER_REDIR_PKT: u16 = 0x000A;
const TS_PROTOCOL_VERSION: u16 = 0x0010;

pub struct Native {
    state: Arc<AppState>,
    tls: TlsAcceptor,
    logins: Semaphore,
    connections: Arc<Semaphore>,
}

impl Native {
    pub fn new(state: Arc<AppState>, tls: Arc<rustls::ServerConfig>) -> Self {
        Native {
            state,
            tls: TlsAcceptor::from(tls),
            logins: Semaphore::new(MAX_LOGINS),
            connections: Arc::new(Semaphore::new(MAX_CONNECTIONS)),
        }
    }

    pub async fn serve(self: Arc<Self>, listener: TcpListener) -> anyhow::Result<()> {
        loop {
            let (tcp, peer) = match listener.accept().await {
                Ok(x) => x,
                Err(e) => {
                    // Out of fds and the like; do not spin.
                    tracing::warn!("accepting an RDP connection: {e}");
                    tokio::time::sleep(Duration::from_millis(100)).await;
                    continue;
                }
            };
            let Ok(slot) = self.connections.clone().try_acquire_owned() else {
                tracing::warn!(ip = %peer.ip().to_canonical(), "too many native RDP connections; dropping");
                continue;
            };
            let me = self.clone();
            tokio::spawn(async move {
                let _slot = slot;
                let ip = peer.ip().to_canonical();
                match me.handle(tcp, ip).await {
                    Ok(()) => tracing::info!(%ip, "native RDP connection closed"),
                    Err(e) => tracing::warn!(%ip, "native RDP connection: {e:#}"),
                }
            });
        }
    }

    async fn handle(&self, mut tcp: TcpStream, ip: IpAddr) -> anyhow::Result<()> {
        let _ = tcp.set_nodelay(true);
        let request = tokio::time::timeout(HANDSHAKE_TIMEOUT, read_tpkt(&mut tcp, MAX_REQUEST))
            .await
            .context("no X.224 request in time")??;
        let cr: X224<nego::ConnectionRequest> =
            ironrdp_core::decode(&request).map_err(|e| anyhow::anyhow!("X.224 request: {e}"))?;
        match routing_token(&cr.0) {
            Some(token) => self.session(tcp, ip, token, &request).await,
            None => {
                let Ok(_slot) = self.logins.try_acquire() else {
                    bail!("too many native RDP logins at once");
                };
                tokio::time::timeout(HANDSHAKE_TIMEOUT * 4, self.login(tcp, ip, request))
                    .await
                    .context("login took too long")?
            }
        }
    }

    /// Step 2: the reconnect with a routing token goes to the user's agent.
    async fn session(
        &self,
        mut tcp: TcpStream,
        ip: IpAddr,
        token: Secret,
        request: &[u8],
    ) -> anyhow::Result<()> {
        let gw = &self.state.gateway;
        let Some((grant, password)) = gw.tokens.redeem(&token.0, std::time::Instant::now()) else {
            bail!("invalid, expired or reused routing token");
        };
        drop(token);
        let client = ip.to_string();
        let (mut agent, theirs) = UnixStream::pair()?;
        gw.agents
            .hand_off(grant.uid, password, client, theirs.into_std()?.into(), AGENT_WAIT)
            .await
            .with_context(|| format!("handing the connection of {} to the agent", grant.username))?;
        agent.write_all(request).await?;
        let confirm = tokio::time::timeout(CONFIRM_TIMEOUT, read_tpkt(&mut agent, MAX_REQUEST))
            .await
            .context("the agent did not confirm in time")??;
        tcp.write_all(&confirm).await?;
        let cc: X224<nego::ConnectionConfirm> =
            ironrdp_core::decode(&confirm).map_err(|e| anyhow::anyhow!("agent's X.224 confirm: {e}"))?;
        match cc.0 {
            nego::ConnectionConfirm::Response { protocol, .. } if protocol == nego::SecurityProtocol::SSL => {
            }
            other => bail!("no TLS with the client ({other:?})"),
        }
        let mut tls = tokio::time::timeout(HANDSHAKE_TIMEOUT, self.tls.accept(tcp))
            .await
            .context("TLS handshake timed out")?
            .context("TLS handshake")?;
        tracing::info!(%ip, user = %grant.username, session = %grant.session_id, "native RDP connection handed to agent");
        // Copies until either side closes; errors here are the peers going away.
        let _ = tokio::io::copy_bidirectional(&mut tls, &mut agent).await;
        let _ = tls.shutdown().await;
        Ok(())
    }

    /// Step 1: authenticate and redirect.
    async fn login(&self, tcp: TcpStream, ip: IpAddr, request: Vec<u8>) -> anyhow::Result<()> {
        let state = &self.state;
        let mut acceptor = Acceptor::new(
            nego::SecurityProtocol::SSL,
            DesktopSize {
                width: state.default_width,
                height: state.default_height,
            },
            Vec::new(),
            None,
        );
        let framed = Framed::<TokioStream<TcpStream>>::new_with_leftover(tcp, BytesMut::from(&request[..]));
        let tcp = match ironrdp_acceptor::accept_begin(framed, &mut acceptor)
            .await
            .context("X.224 (the client must allow TLS security, not only NLA)")?
        {
            BeginResult::ShouldUpgrade(tcp) => tcp,
            BeginResult::Continue(_) => bail!("the client does not offer TLS security"),
        };
        let tls = self.tls.accept(tcp).await.context("TLS handshake")?;
        acceptor.mark_security_upgrade_as_done();
        let mut framed = Framed::<TokioStream<_>>::new(tls);

        let (credentials, size) = until_credentials(&mut framed, &mut acceptor).await?;
        let (width, height) = size.unwrap_or((state.default_width, state.default_height));
        let username = credentials.username.clone();
        let login = crate::login::authenticate(
            state,
            ip,
            Credentials::Password {
                username: credentials.username,
                password: credentials.password,
            },
            width,
            height,
            Password::Separate,
        )
        .await;
        let reply = match login {
            Ok(LoggedIn {
                username,
                token,
                password,
                ..
            }) => {
                tracing::info!(%ip, user = %username, "redirecting the native RDP client to its session");
                redirection_pdu(&routing_cookie(&token), &username, &password.0)?
            }
            Err(e) => {
                tracing::warn!(%ip, user = %username, error = ?e, "native RDP login refused");
                error_pdus(error_code(e))?
            }
        };
        framed.write_all(&reply).await.context("sending the reply")?;
        let (mut tls, _) = framed.into_inner();
        let _ = tls.shutdown().await;
        Ok(())
    }
}

/// Credentials from the Client Info PDU, the client's desktop size from its Core Data.
struct ClientLogin {
    username: String,
    password: Secret,
}

/// Run the acceptor up to the Demand Active PDU, which we never send. Returns what the
/// client told us on the way.
async fn until_credentials<S>(
    framed: &mut Framed<S>,
    acceptor: &mut Acceptor,
) -> anyhow::Result<(ClientLogin, Option<(u16, u16)>)>
where
    S: ironrdp_async::FramedRead + ironrdp_async::FramedWrite,
{
    let mut buf = WriteBuf::new();
    let mut credentials = None;
    let mut size = None;
    loop {
        let state = acceptor
            .state()
            .as_any()
            .downcast_ref::<AcceptorState>()
            .context("unexpected acceptor state type")?;
        let waiting_for_info = matches!(state, AcceptorState::SecureSettingsExchange { .. });
        let waiting_for_core = matches!(state, AcceptorState::BasicSettingsWaitInitial { .. });
        if matches!(state, AcceptorState::CapabilitiesSendServer { .. }) {
            break;
        }
        let input = match acceptor.next_pdu_hint() {
            Some(hint) => Some(
                tokio::time::timeout(HANDSHAKE_TIMEOUT, framed.read_by_hint(hint))
                    .await
                    .context("the client stalled")?
                    .context("reading from the client")?,
            ),
            None => None,
        };
        let received_at = input.as_ref().and(framed.last_read_at());
        let input = input.as_deref().unwrap_or(&[]);
        if waiting_for_core {
            size = client_size(input);
        }
        if waiting_for_info {
            credentials = Some(client_credentials(input)?);
        }
        buf.clear();
        let written = acceptor
            .step(input, received_at, &mut buf)
            .context("RDP handshake")?;
        if let Some(n) = written.size() {
            framed
                .write_all(&buf[..n])
                .await
                .context("writing to the client")?;
        }
    }
    Ok((credentials.context("no Client Info PDU")?, size))
}

/// The desktop size from the MCS Connect Initial (GCC Client Core Data), if usable.
fn client_size(input: &[u8]) -> Option<(u16, u16)> {
    let data: X224<ironrdp_pdu::x224::X224Data<'_>> = ironrdp_core::decode(input).ok()?;
    let ci: mcs::ConnectInitial = ironrdp_core::decode(data.0.data.as_ref()).ok()?;
    let core = &ci.conference_create_request.gcc_blocks().core;
    let ok = |n: u16| (MIN_DIMENSION..=MAX_DIMENSION).contains(&n).then_some(n & !1);
    Some((ok(core.desktop_width)?, ok(core.desktop_height)?))
}

fn client_credentials(input: &[u8]) -> anyhow::Result<ClientLogin> {
    let data: X224<mcs::SendDataRequest<'_>> =
        ironrdp_core::decode(input).map_err(|e| anyhow::anyhow!("Client Info PDU: {e}"))?;
    let info: ClientInfoPdu = ironrdp_core::decode(data.0.user_data.as_ref())
        .map_err(|e| anyhow::anyhow!("Client Info PDU: {e}"))?;
    let mut c = info.client_info.credentials;
    Ok(ClientLogin {
        username: std::mem::take(&mut c.username),
        password: Secret(std::mem::take(&mut c.password)),
    })
}

/// The one-time token from a routing token `Cookie: msts=<token>`, if the request has one.
fn routing_token(cr: &nego::ConnectionRequest) -> Option<Secret> {
    match &cr.nego_data {
        Some(nego::NegoRequestData::RoutingToken(t)) => Some(Secret(t.0.trim().to_string())),
        _ => None,
    }
}

/// The load balance info a redirected client sends back verbatim as its routing token.
fn routing_cookie(token: &str) -> Vec<u8> {
    format!("Cookie: msts={token}\r\n").into_bytes()
}

fn utf16z(s: &str) -> Vec<u8> {
    s.encode_utf16().chain([0]).flat_map(u16::to_le_bytes).collect()
}

/// An Enhanced Security Server Redirection PDU (MS-RDPBCGR 2.2.13.3.1): reconnect to this
/// server with `routing` as the routing token, `username` and `password`. Strings are
/// NUL-terminated UTF-16, which FreeRDP insists on for the password too.
fn redirection_pdu(routing: &[u8], username: &str, password: &str) -> anyhow::Result<Vec<u8>> {
    let user = utf16z(username);
    let pass = zeroize::Zeroizing::new(utf16z(password));
    let mut redir = Vec::new();
    redir.extend(SEC_REDIRECTION_PKT.to_le_bytes());
    redir.extend([0, 0]); // length, filled in below
    redir.extend(0u32.to_le_bytes()); // session ID
    redir.extend((LB_LOAD_BALANCE_INFO | LB_USERNAME | LB_PASSWORD).to_le_bytes());
    for field in [routing, &user, &pass] {
        redir.extend(u32::try_from(field.len())?.to_le_bytes());
        redir.extend_from_slice(field);
    }
    redir.extend([0; 8]); // pad
    let len = u16::try_from(redir.len()).context("redirection packet too long")?;
    redir[2..4].copy_from_slice(&len.to_le_bytes());

    // Share Control Header, pad2Octets, the packet.
    let mut share = Vec::with_capacity(redir.len() + 8);
    share.extend(u16::try_from(redir.len() + 8)?.to_le_bytes());
    share.extend((PDUTYPE_SERVER_REDIR_PKT | TS_PROTOCOL_VERSION).to_le_bytes());
    share.extend(IO_CHANNEL_ID.to_le_bytes());
    share.extend([0, 0]);
    share.extend(redir);
    let pdu = ironrdp_pdu::encode_vec(&X224(mcs::SendDataIndication {
        initiator_id: USER_CHANNEL_ID,
        channel_id: IO_CHANNEL_ID,
        user_data: share.into(),
    }))?;
    Ok(pdu)
}

fn error_code(e: LoginError) -> ProtocolIndependentCode {
    match e {
        LoginError::AuthFailed | LoginError::NotAllowed | LoginError::AccountUnavailable => {
            ProtocolIndependentCode::ServerInsufficientPrivileges
        }
        LoginError::InvalidRequest => ProtocolIndependentCode::ServerFreshCredentialsRequired,
        LoginError::RateLimited
        | LoginError::Busy
        | LoginError::LocalSession
        | LoginError::Unavailable
        | LoginError::Internal => ProtocolIndependentCode::ServerDeniedConnection,
    }
}

/// Set Error Info, then MCS Disconnect Provider Ultimatum: why the server hangs up.
fn error_pdus(code: ProtocolIndependentCode) -> anyhow::Result<Vec<u8>> {
    use ironrdp_pdu::{
        mcs::{DisconnectProviderUltimatum, DisconnectReason, SendDataIndication},
        rdp::{
            client_info::CompressionType,
            headers::{
                CompressionFlags, ShareControlHeader, ShareControlPdu, ShareDataHeader, ShareDataPdu,
                StreamPriority,
            },
        },
    };
    let info = ShareControlHeader {
        share_id: 0,
        pdu_source: IO_CHANNEL_ID,
        share_control_pdu: ShareControlPdu::Data(ShareDataHeader {
            share_data_pdu: ShareDataPdu::ServerSetErrorInfo(ServerSetErrorInfoPdu(
                ErrorInfo::ProtocolIndependentCode(code),
            )),
            stream_priority: StreamPriority::Undefined,
            compression_flags: CompressionFlags::empty(),
            compression_type: CompressionType::K8,
        }),
    };
    let mut out = ironrdp_pdu::encode_vec(&X224(SendDataIndication {
        initiator_id: USER_CHANNEL_ID,
        channel_id: IO_CHANNEL_ID,
        user_data: ironrdp_pdu::encode_vec(&info)?.into(),
    }))?;
    out.extend(ironrdp_pdu::encode_vec(&X224(
        DisconnectProviderUltimatum::from_reason(DisconnectReason::ProviderInitiated),
    ))?);
    Ok(out)
}

/// Read one TPKT-framed PDU of at most `max` bytes.
async fn read_tpkt<R: AsyncRead + Unpin>(r: &mut R, max: usize) -> anyhow::Result<Vec<u8>> {
    let mut pdu = vec![0u8; 4];
    r.read_exact(&mut pdu).await.context("closed before a PDU")?;
    if pdu[0] != 3 {
        bail!("not TPKT");
    }
    let len = usize::from(u16::from_be_bytes([pdu[2], pdu[3]]));
    if !(7..=max).contains(&len) {
        bail!("bad TPKT length {len}");
    }
    pdu.resize(len, 0);
    r.read_exact(&mut pdu[4..]).await?;
    Ok(pdu)
}

/// Where native clients connect (`services.plsrdp.rdp`).
pub async fn listen(addr: SocketAddr) -> anyhow::Result<TcpListener> {
    TcpListener::bind(addr)
        .await
        .with_context(|| format!("listening for RDP on {addr}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn le16(b: &[u8], at: usize) -> u16 {
        u16::from_le_bytes([b[at], b[at + 1]])
    }

    fn le32(b: &[u8], at: usize) -> u32 {
        u32::from_le_bytes(b[at..at + 4].try_into().unwrap())
    }

    #[test]
    fn redirection_pdu_layout() {
        let pdu = redirection_pdu(b"Cookie: msts=abc\r\n", "al", "t0").unwrap();
        let ind = mcs::decode_send_data_indication(&pdu).unwrap();
        assert_eq!(
            (ind.initiator_id, ind.channel_id),
            (USER_CHANNEL_ID, IO_CHANNEL_ID)
        );
        let s: &[u8] = ind.user_data;
        assert_eq!(usize::from(le16(s, 0)), s.len(), "share control totalLength");
        assert_eq!(le16(s, 2), 0x1A, "PDUTYPE_SERVER_REDIR_PKT, version 1");
        let r = &s[8..];
        assert_eq!(le16(r, 0), SEC_REDIRECTION_PKT);
        assert_eq!(usize::from(le16(r, 2)), r.len());
        assert_eq!(le32(r, 8), LB_LOAD_BALANCE_INFO | LB_USERNAME | LB_PASSWORD);
        let mut at = 12;
        let mut field = || {
            let n = le32(r, at) as usize;
            let f = r[at + 4..at + 4 + n].to_vec();
            at += 4 + n;
            f
        };
        assert_eq!(field(), b"Cookie: msts=abc\r\n");
        assert_eq!(field(), [b'a', 0, b'l', 0, 0, 0], "NUL-terminated UTF-16");
        assert_eq!(field(), [b't', 0, b'0', 0, 0, 0]);
        assert_eq!(r.len() - at, 8, "pad");
    }

    #[test]
    fn routing_token_round_trip() {
        // What a client sends back: the load balance info, verbatim.
        let token = "ab".repeat(32);
        let mut cr = vec![3, 0, 0, 0, 0, 0xe0, 0, 0, 0, 0, 0];
        cr.extend(routing_cookie(&token));
        cr.extend([1, 0, 8, 0, 1, 0, 0, 0]); // RDP_NEG_REQ: TLS
        let len = u16::try_from(cr.len()).unwrap();
        cr[2..4].copy_from_slice(&len.to_be_bytes());
        cr[4] = u8::try_from(cr.len() - 5).unwrap();
        let decoded: X224<nego::ConnectionRequest> = ironrdp_core::decode(&cr).unwrap();
        assert_eq!(routing_token(&decoded.0).unwrap().0, token);
        assert_eq!(decoded.0.protocol, nego::SecurityProtocol::SSL);

        // A first connection names the user in a cookie, which is not a routing token.
        let first = nego::ConnectionRequest {
            nego_data: Some(nego::NegoRequestData::cookie("alice".into())),
            flags: nego::RequestFlags::empty(),
            protocol: nego::SecurityProtocol::SSL,
            correlation_info: None,
        };
        assert!(routing_token(&first).is_none());
    }

    #[test]
    fn errors_are_error_info_then_ultimatum() {
        let b = error_pdus(ProtocolIndependentCode::ServerDeniedConnection).unwrap();
        let first = usize::from(u16::from_be_bytes([b[2], b[3]]));
        let ind = mcs::decode_send_data_indication(&b[..first]).unwrap();
        match ironrdp_pdu::rdp::headers::decode_io_channel(ind).unwrap() {
            ironrdp_pdu::rdp::headers::IoChannelPdu::Data(d) => assert!(matches!(
                d.pdu,
                ironrdp_pdu::rdp::headers::ShareDataPdu::ServerSetErrorInfo(ServerSetErrorInfoPdu(
                    ErrorInfo::ProtocolIndependentCode(ProtocolIndependentCode::ServerDeniedConnection)
                ))
            )),
            _ => panic!("not a data PDU"),
        }
        assert!(b.len() > first, "the ultimatum follows");
    }

    #[test]
    fn bad_passwords_read_as_missing_privileges() {
        assert_eq!(
            error_code(LoginError::AuthFailed),
            ProtocolIndependentCode::ServerInsufficientPrivileges
        );
        assert_eq!(
            error_code(LoginError::LocalSession),
            ProtocolIndependentCode::ServerDeniedConnection
        );
    }

    #[tokio::test]
    async fn tpkt_limits() {
        let mut ok: &[u8] = &[3, 0, 0, 7, 2, 0xf0, 0x80];
        assert_eq!(read_tpkt(&mut ok, 64).await.unwrap().len(), 7);
        let mut big: &[u8] = &[3, 0, 0x10, 0, 0];
        assert!(read_tpkt(&mut big, 64).await.is_err());
        let mut http: &[u8] = b"GET / HTTP/1.1\r\n";
        assert!(read_tpkt(&mut http, 64).await.is_err());
    }
}
