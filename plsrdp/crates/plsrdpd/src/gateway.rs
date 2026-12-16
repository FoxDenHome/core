//! `GET /rdp`: the WebSocket side of RDCleanPath (docs/spikes/S5.md, Q7 option b).
//!
//! 1. Read one RDCleanPath request. `proxy_auth` is a one-time token; `destination` is ignored.
//! 2. Redeem the token, hand one end of a fresh socketpair to that user's agent.
//! 3. Forward the client's X.224 Connection Request, read the Connection Confirm back.
//! 4. Reply with the confirm and our own HTTPS certificate (the client only parses it).
//! 5. Relay bytes between WebSocket binary messages and the socket. No RDP-level TLS:
//!    the agent runs `TransportTls::AlreadyDone`, and WSS protects the browser leg.

use std::{net::SocketAddr, sync::Arc, time::Duration};

use anyhow::{Context, bail};
use axum::{
    extract::{
        ConnectInfo, State,
        ws::{Message, WebSocket, WebSocketUpgrade},
    },
    response::Response,
};
use ironrdp_rdcleanpath::{DetectionResult, RDCleanPathMessage, RDCleanPathPdu};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::UnixStream,
};

use crate::{
    AppState,
    agents::Registry,
    tokens::{Grant, TokenStore},
};

/// The RDCleanPath request carries an X.224 request and a token: a few hundred bytes.
const MAX_REQUEST: usize = 16 * 1024;
/// X.224 Connection Confirm (or a negotiation failure) is ~20 bytes; TPKT allows 64 KiB.
const MAX_CONFIRM: usize = 4096;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(15);
/// How long to wait for the agent of a session that is still starting.
const AGENT_WAIT: Duration = Duration::from_secs(60);
const CONFIRM_TIMEOUT: Duration = Duration::from_secs(30);
/// Reported to the client as the server address; it only logs it.
const SERVER_ADDR: &str = "127.0.0.1:3389";

/// A message-oriented duplex transport: the WebSocket, or a channel pair in tests.
pub(crate) trait Wire {
    /// Next binary payload; `None` when the peer closed.
    async fn recv(&mut self) -> anyhow::Result<Option<Vec<u8>>>;
    async fn send(&mut self, data: Vec<u8>) -> anyhow::Result<()>;
}

impl Wire for WebSocket {
    async fn recv(&mut self) -> anyhow::Result<Option<Vec<u8>>> {
        loop {
            match WebSocket::recv(self).await {
                None | Some(Ok(Message::Close(_))) => return Ok(None),
                Some(Ok(Message::Binary(b))) => return Ok(Some(b.into())),
                Some(Ok(Message::Ping(_) | Message::Pong(_))) => continue,
                Some(Ok(Message::Text(_))) => bail!("unexpected text message"),
                Some(Err(e)) => return Err(e.into()),
            }
        }
    }

    async fn send(&mut self, data: Vec<u8>) -> anyhow::Result<()> {
        Ok(WebSocket::send(self, Message::Binary(data.into())).await?)
    }
}

pub async fn handler(
    ws: WebSocketUpgrade,
    State(state): State<Arc<AppState>>,
    ConnectInfo(peer): ConnectInfo<SocketAddr>,
) -> Response {
    ws.max_message_size(1 << 20)
        .on_upgrade(move |mut socket| async move {
            let ip = peer.ip().to_canonical();
            match serve(&mut socket, &state.gateway, ip.to_string()).await {
                Ok(()) => tracing::info!(%ip, "RDP connection closed"),
                Err(e) => tracing::warn!(%ip, "RDP connection: {e:#}"),
            }
        })
}

pub struct Gateway {
    pub tokens: Arc<TokenStore>,
    pub agents: Arc<Registry>,
    /// DER of our HTTPS leaf certificate, sent in the RDCleanPath response.
    pub cert_der: Vec<u8>,
}

async fn read_request<W: Wire>(wire: &mut W) -> anyhow::Result<RDCleanPathPdu> {
    let mut buf = Vec::new();
    loop {
        // A DER SEQUENCE; fail at once on anything else instead of waiting for more bytes.
        if buf.first().is_some_and(|&b| b != 0x30) {
            bail!("not an RDCleanPath request");
        }
        match RDCleanPathPdu::detect(&buf) {
            DetectionResult::Detected { total_length, .. } => {
                if total_length > MAX_REQUEST {
                    bail!("RDCleanPath request of {total_length} bytes is too large");
                }
                if buf.len() >= total_length {
                    if buf.len() > total_length {
                        bail!("data after the RDCleanPath request");
                    }
                    return RDCleanPathPdu::from_der(&buf).context("decoding RDCleanPath request");
                }
            }
            DetectionResult::NotEnoughBytes => {}
            DetectionResult::Failed => bail!("not an RDCleanPath request"),
        }
        let more = wire.recv().await?.context("client closed before its request")?;
        if buf.len() + more.len() > MAX_REQUEST {
            bail!("RDCleanPath request too large");
        }
        buf.extend_from_slice(&more);
    }
}

/// Read one TPKT-framed PDU (X.224 Connection Confirm).
async fn read_tpkt(s: &mut UnixStream) -> anyhow::Result<Vec<u8>> {
    let mut pdu = vec![0u8; 4];
    s.read_exact(&mut pdu)
        .await
        .context("agent closed before confirming")?;
    if pdu[0] != 3 {
        bail!("agent reply is not TPKT");
    }
    let len = usize::from(u16::from_be_bytes([pdu[2], pdu[3]]));
    if !(4..=MAX_CONFIRM).contains(&len) {
        bail!("bad TPKT length {len}");
    }
    pdu.resize(len, 0);
    s.read_exact(&mut pdu[4..]).await?;
    Ok(pdu)
}

async fn reply<W: Wire>(wire: &mut W, pdu: RDCleanPathPdu) -> anyhow::Result<()> {
    wire.send(pdu.to_der().context("encoding RDCleanPath reply")?)
        .await
}

impl Gateway {
    /// Steps 1-4. Returns the socket to relay, or the error reply to send.
    async fn connect<W: Wire>(
        &self,
        wire: &mut W,
        client: &str,
    ) -> anyhow::Result<Result<(UnixStream, Grant), RDCleanPathPdu>> {
        let req = tokio::time::timeout(REQUEST_TIMEOUT, read_request(wire))
            .await
            .context("no RDCleanPath request in time")??;
        let (proxy_auth, x224) = match req.into_message() {
            Ok(RDCleanPathMessage::Request {
                proxy_auth,
                x224_connection_request,
                ..
            }) => (plsrdp_ipc::agent::Secret(proxy_auth), x224_connection_request),
            Ok(_) | Err(_) => {
                tracing::warn!(client, "RDCleanPath: not a connection request");
                return Ok(Err(RDCleanPathPdu::new_http_error(400)));
            }
        };
        let Some((grant, password)) = self.tokens.redeem(&proxy_auth.0, std::time::Instant::now()) else {
            tracing::warn!(client, "RDCleanPath: invalid, expired or reused token");
            return Ok(Err(RDCleanPathPdu::new_http_error(401)));
        };

        let (mut ours, theirs) = UnixStream::pair()?;
        let theirs = theirs.into_std()?;
        if let Err(e) = self
            .agents
            .hand_off(grant.uid, password, client.to_string(), theirs.into(), AGENT_WAIT)
            .await
        {
            tracing::warn!(client, user = %grant.username, "handing the connection to the agent failed: {e:#}");
            return Ok(Err(RDCleanPathPdu::new_http_error(503)));
        }

        ours.write_all(x224.as_bytes()).await?;
        let confirm = match tokio::time::timeout(CONFIRM_TIMEOUT, read_tpkt(&mut ours)).await {
            Ok(Ok(c)) => c,
            Ok(Err(e)) => {
                tracing::warn!(client, user = %grant.username, "X.224 with the agent failed: {e:#}");
                return Ok(Err(RDCleanPathPdu::new_general_error()));
            }
            Err(_) => {
                tracing::warn!(client, user = %grant.username, "the agent did not confirm in time");
                return Ok(Err(RDCleanPathPdu::new_general_error()));
            }
        };
        let resp = RDCleanPathPdu::new_response(SERVER_ADDR.into(), confirm, [self.cert_der.clone()])
            .context("building RDCleanPath response")?;
        reply(wire, resp).await?;
        Ok(Ok((ours, grant)))
    }
}

/// Run one client connection to completion.
pub async fn serve<W: Wire>(wire: &mut W, gw: &Gateway, client: String) -> anyhow::Result<()> {
    let (sock, grant) = match gw.connect(wire, &client).await? {
        Ok(x) => x,
        Err(err_reply) => {
            reply(wire, err_reply).await?;
            return Ok(());
        }
    };
    tracing::info!(%client, user = %grant.username, session = %grant.session_id, "RDP connection handed to agent");
    relay(wire, sock).await
}

async fn relay<W: Wire>(wire: &mut W, sock: UnixStream) -> anyhow::Result<()> {
    let (mut rd, mut wr) = sock.into_split();
    let mut buf = vec![0u8; 64 * 1024];
    loop {
        tokio::select! {
            m = wire.recv() => match m? {
                Some(data) => wr.write_all(&data).await.context("writing to agent")?,
                None => return Ok(()),
            },
            n = rd.read(&mut buf) => match n.context("reading from agent")? {
                0 => return Ok(()),
                n => wire.send(buf[..n].to_vec()).await?,
            },
        }
    }
}

#[cfg(test)]
mod tests {
    use std::time::Instant;

    use plsrdp_ipc::{
        agent::{AgentToDaemon, DaemonToAgent, MAX_PACKET, PROTOCOL_VERSION},
        seqpacket::{Peer, SeqPacket},
    };
    use tokio::sync::mpsc;

    use super::*;
    use crate::tokens::Password;

    /// The client side of the WebSocket, as channels.
    struct ChanWire {
        rx: mpsc::Receiver<Vec<u8>>,
        tx: mpsc::Sender<Vec<u8>>,
    }

    impl Wire for ChanWire {
        async fn recv(&mut self) -> anyhow::Result<Option<Vec<u8>>> {
            Ok(self.rx.recv().await)
        }
        async fn send(&mut self, data: Vec<u8>) -> anyhow::Result<()> {
            self.tx.send(data).await.map_err(|_| anyhow::anyhow!("closed"))
        }
    }

    fn wires() -> (ChanWire, ChanWire) {
        let (a_tx, a_rx) = mpsc::channel(16);
        let (b_tx, b_rx) = mpsc::channel(16);
        (ChanWire { rx: a_rx, tx: b_tx }, ChanWire { rx: b_rx, tx: a_tx })
    }

    const CR: &[u8] = &[3, 0, 0, 11, 6, 0xe0, 0, 0, 0, 0, 0];
    const CC: &[u8] = &[3, 0, 0, 11, 6, 0xd0, 0, 0, 0x12, 0x34, 0];

    /// An agent that confirms X.224 and then echoes; reports the password it was given.
    async fn spawn_agent(reg: &Arc<Registry>, uid: u32) -> mpsc::Receiver<String> {
        let (ours, theirs) = SeqPacket::pair().unwrap();
        let r = reg.clone();
        tokio::spawn(async move {
            r.handle_agent(
                theirs,
                Peer {
                    uid,
                    gid: uid,
                    pid: 1,
                },
            )
            .await
        });
        ours.send_msg(
            &AgentToDaemon::Hello {
                version: PROTOCOL_VERSION,
            },
            None,
            MAX_PACKET,
        )
        .await
        .unwrap();
        let (tok_tx, tok_rx) = mpsc::channel(4);
        tokio::spawn(async move {
            while let Ok(Some((DaemonToAgent::Connection { password, .. }, fds))) =
                ours.recv_msg::<DaemonToAgent>(MAX_PACKET).await
            {
                tok_tx.send(password.0.clone()).await.unwrap();
                let std = std::os::unix::net::UnixStream::from(fds.into_iter().next().unwrap());
                std.set_nonblocking(true).unwrap();
                let mut s = UnixStream::from_std(std).unwrap();
                tokio::spawn(async move {
                    let mut cr = vec![0u8; CR.len()];
                    s.read_exact(&mut cr).await.unwrap();
                    assert_eq!(cr, CR);
                    s.write_all(CC).await.unwrap();
                    let mut b = [0u8; 256];
                    loop {
                        let n = s.read(&mut b).await.unwrap();
                        if n == 0 {
                            break;
                        }
                        s.write_all(&b[..n]).await.unwrap();
                    }
                });
            }
        });
        tok_rx
    }

    fn gateway(reg: Arc<Registry>) -> Arc<Gateway> {
        Arc::new(Gateway {
            tokens: Arc::new(TokenStore::new(Duration::from_secs(60), 16)),
            agents: reg,
            cert_der: vec![0x30, 0x00],
        })
    }

    fn grant(uid: u32) -> Grant {
        Grant {
            uid,
            username: format!("u{uid}"),
            session_id: "1".into(),
        }
    }

    async fn request(client: &mut ChanWire, token: &str, split: bool) {
        let pdu = RDCleanPathPdu::new_request(CR.to_vec(), "ignored:3389".into(), token.into(), None)
            .unwrap()
            .to_der()
            .unwrap();
        if split {
            let (a, b) = pdu.split_at(5);
            client.send(a.to_vec()).await.unwrap();
            client.send(b.to_vec()).await.unwrap();
        } else {
            client.send(pdu).await.unwrap();
        }
    }

    async fn response(client: &mut ChanWire) -> RDCleanPathMessage {
        let b = client.recv().await.unwrap().unwrap();
        RDCleanPathPdu::from_der(&b).unwrap().into_message().unwrap()
    }

    fn start(gw: &Arc<Gateway>) -> (ChanWire, tokio::task::JoinHandle<anyhow::Result<()>>) {
        let (client, mut server) = wires();
        let gw = gw.clone();
        let task = tokio::spawn(async move { serve(&mut server, &gw, "192.0.2.9".into()).await });
        (client, task)
    }

    #[tokio::test]
    async fn full_handshake_then_relay() {
        let reg = Arc::new(Registry::default());
        let mut alice_tokens = spawn_agent(&reg, 1000).await;
        let mut bob_tokens = spawn_agent(&reg, 1001).await;
        let gw = gateway(reg);
        let token = gw
            .tokens
            .issue(grant(1000), Password::SameAsToken, Instant::now())
            .token;

        let (mut client, task) = start(&gw);
        request(&mut client, &token, true).await;
        match response(&mut client).await {
            RDCleanPathMessage::Response {
                x224_connection_response,
                server_cert_chain,
                ..
            } => {
                assert_eq!(x224_connection_response.as_bytes(), CC);
                assert_eq!(server_cert_chain[0].as_bytes(), &[0x30, 0x00]);
            }
            other => panic!("expected a response, got {other:?}"),
        }
        assert_eq!(
            alice_tokens.recv().await.unwrap(),
            token,
            "the agent gets the token as the password to expect"
        );
        assert!(bob_tokens.try_recv().is_err(), "bob's agent is never involved");

        client.send(b"hello agent".to_vec()).await.unwrap();
        assert_eq!(client.recv().await.unwrap().unwrap(), b"hello agent");
        drop(client);
        task.await.unwrap().unwrap();
    }

    #[tokio::test]
    async fn bad_and_reused_tokens_get_401() {
        let reg = Arc::new(Registry::default());
        let _agent = spawn_agent(&reg, 1000).await;
        let gw = gateway(reg);
        let token = gw
            .tokens
            .issue(grant(1000), Password::SameAsToken, Instant::now())
            .token;

        let (mut c, _t) = start(&gw);
        request(&mut c, &token, false).await;
        assert!(matches!(
            response(&mut c).await,
            RDCleanPathMessage::Response { .. }
        ));

        for bad in [token.as_str(), "nope", &"0".repeat(64)] {
            let (mut c, t) = start(&gw);
            request(&mut c, bad, false).await;
            match response(&mut c).await {
                RDCleanPathMessage::GeneralErr(e) => assert_eq!(e.http_status_code, Some(401)),
                other => panic!("expected 401, got {other:?}"),
            }
            t.await.unwrap().unwrap();
        }
    }

    #[tokio::test]
    async fn garbage_is_rejected_without_reply() {
        let gw = gateway(Arc::new(Registry::default()));
        let (mut c, t) = start(&gw);
        c.send(b"GET / HTTP/1.1\r\n".to_vec()).await.unwrap();
        assert!(t.await.unwrap().is_err());
    }
}
