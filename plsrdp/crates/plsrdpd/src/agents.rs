//! Registry of session agents.
//!
//! Each agent connects to plsrdpd's registry socket (`SOCK_SEQPACKET`, world-connectable)
//! and is identified only by the uid the kernel reports for it (`SO_PEERCRED`). A user can
//! therefore only ever register an agent for themselves. RDP connections are handed to the
//! agent of the token's uid as one end of a socketpair (`SCM_RIGHTS`).
//!
//! The agent runs in the user's systemd manager (`user@.service`), not in the session
//! scope, so logind cannot map its pid to the session (`GetSessionByPID` fails for it).
//! plsrdp-helper keeps at most one plsrdp session per user (docs/spikes/S4.md), so the uid
//! identifies the session.

use std::{
    collections::HashMap,
    os::fd::{AsFd, OwnedFd},
    path::Path,
    pin::pin,
    sync::{
        Arc, Mutex,
        atomic::{AtomicU64, Ordering},
    },
    time::Duration,
};

use anyhow::{Context, bail};
use plsrdp_ipc::{
    agent::{AgentToDaemon, DaemonToAgent, MAX_PACKET, PROTOCOL_VERSION, Secret},
    seqpacket::{Peer, SeqPacket, SeqPacketListener},
};
use tokio::sync::{Notify, mpsc, oneshot};

const HELLO_TIMEOUT: Duration = Duration::from_secs(10);

struct Handoff {
    password: Secret,
    client: String,
    fd: OwnedFd,
    sent: oneshot::Sender<anyhow::Result<()>>,
}

struct Entry {
    id: u64,
    tx: mpsc::Sender<Handoff>,
}

#[derive(Default)]
pub struct Registry {
    agents: Mutex<HashMap<u32, Entry>>,
    changed: Notify,
    next_id: AtomicU64,
}

impl Registry {
    fn sender(&self, uid: u32) -> Option<mpsc::Sender<Handoff>> {
        let agents = self.agents.lock().unwrap_or_else(|e| e.into_inner());
        agents.get(&uid).map(|e| e.tx.clone())
    }

    #[cfg(test)]
    pub fn is_registered(&self, uid: u32) -> bool {
        self.sender(uid).is_some_and(|s| !s.is_closed())
    }

    /// Hand `fd` to the agent of `uid`, with the RDP `password` its client must use, waiting up to `wait` for it to register (a session
    /// that was just created is still starting Plasma).
    pub async fn hand_off(
        &self,
        uid: u32,
        password: Secret,
        client: String,
        fd: OwnedFd,
        wait: Duration,
    ) -> anyhow::Result<()> {
        let tx = tokio::time::timeout(wait, async {
            loop {
                let mut changed = pin!(self.changed.notified());
                changed.as_mut().enable();
                if let Some(tx) = self.sender(uid).filter(|s| !s.is_closed()) {
                    return tx;
                }
                changed.await;
            }
        })
        .await
        .map_err(|_| anyhow::anyhow!("no agent registered for uid {uid} within {wait:?}"))?;
        let (sent, result) = oneshot::channel();
        tx.send(Handoff {
            password,
            client,
            fd,
            sent,
        })
        .await
        .map_err(|_| anyhow::anyhow!("the agent of uid {uid} went away"))?;
        result
            .await
            .map_err(|_| anyhow::anyhow!("the agent of uid {uid} went away"))?
    }

    fn insert(&self, uid: u32, tx: mpsc::Sender<Handoff>) -> u64 {
        let id = self.next_id.fetch_add(1, Ordering::Relaxed);
        let old = self
            .agents
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .insert(uid, Entry { id, tx });
        if old.is_some() {
            // Newest wins: an agent that restarted reconnects before we notice the old EOF.
            tracing::info!(uid, "agent re-registered, replacing the previous connection");
        }
        self.changed.notify_waiters();
        id
    }

    /// Remove the registration `id` of `uid`, unless a newer one replaced it already.
    fn remove(&self, uid: u32, id: u64) -> bool {
        let mut agents = self.agents.lock().unwrap_or_else(|e| e.into_inner());
        let current = agents.get(&uid).is_some_and(|e| e.id == id);
        if current {
            agents.remove(&uid);
        }
        current
    }

    /// Serve one agent connection until it closes or is replaced.
    pub async fn handle_agent(&self, sock: SeqPacket, peer: Peer) -> anyhow::Result<()> {
        let hello = tokio::time::timeout(HELLO_TIMEOUT, sock.recv_msg::<AgentToDaemon>(MAX_PACKET))
            .await
            .context("agent sent no hello")??;
        match hello {
            Some((AgentToDaemon::Hello { version }, _)) if version == PROTOCOL_VERSION => {}
            Some((AgentToDaemon::Hello { version }, _)) => {
                bail!("agent speaks protocol {version}, we speak {PROTOCOL_VERSION}")
            }
            None => return Ok(()),
        }
        let (tx, mut rx) = mpsc::channel::<Handoff>(4);
        let id = self.insert(peer.uid, tx);
        tracing::info!(uid = peer.uid, pid = peer.pid, "agent registered");

        let mut buf = [0u8; 64];
        let result = loop {
            tokio::select! {
                h = rx.recv() => {
                    // None: replaced by a newer registration of the same uid.
                    let Some(h) = h else { break Ok(()) };
                    let msg = DaemonToAgent::Connection { password: h.password, client: h.client };
                    let r = sock.send_msg(&msg, Some(h.fd.as_fd()), MAX_PACKET).await;
                    let failed = r.is_err();
                    let _ = h.sent.send(r.map_err(anyhow::Error::from));
                    if failed {
                        break Err(anyhow::anyhow!("sending to the agent failed"));
                    }
                }
                r = sock.recv(&mut buf) => match r {
                    Ok((0, _)) => break Ok(()),
                    // Agents send nothing after the hello.
                    Ok(_) => break Err(anyhow::anyhow!("unexpected message from agent")),
                    Err(e) => break Err(e.into()),
                },
            }
        };
        if self.remove(peer.uid, id) {
            tracing::info!(uid = peer.uid, pid = peer.pid, "agent unregistered");
        } else {
            tracing::info!(uid = peer.uid, pid = peer.pid, "replaced agent connection closed");
        }
        result
    }

    /// Accept agents on `path` forever.
    pub async fn serve(self: Arc<Self>, path: &Path) -> anyhow::Result<()> {
        use std::os::unix::fs::PermissionsExt;
        let listener =
            SeqPacketListener::bind(path).with_context(|| format!("binding {}", path.display()))?;
        // Any user may connect; the kernel-reported uid decides what they register as.
        std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o666))?;
        tracing::info!(socket = %path.display(), "accepting session agents");
        loop {
            let (sock, peer) = match listener.accept().await {
                Ok(x) => x,
                Err(e) => {
                    tracing::warn!("accepting agent failed: {e}");
                    tokio::time::sleep(Duration::from_millis(100)).await;
                    continue;
                }
            };
            let reg = self.clone();
            tokio::spawn(async move {
                if let Err(e) = reg.handle_agent(sock, peer).await {
                    tracing::warn!(uid = peer.uid, "agent connection: {e:#}");
                }
            });
        }
    }
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};

    use super::*;

    pub(crate) async fn fake_agent(reg: &Arc<Registry>, uid: u32) -> SeqPacket {
        let (ours, theirs) = SeqPacket::pair().unwrap();
        let peer = Peer {
            uid,
            gid: uid,
            pid: 1,
        };
        let r = reg.clone();
        tokio::spawn(async move { r.handle_agent(theirs, peer).await });
        ours.send_msg(
            &AgentToDaemon::Hello {
                version: PROTOCOL_VERSION,
            },
            None,
            MAX_PACKET,
        )
        .await
        .unwrap();
        while !reg.is_registered(uid) {
            tokio::task::yield_now().await;
        }
        ours
    }

    fn pair() -> (std::os::unix::net::UnixStream, OwnedFd) {
        let (a, b) = std::os::unix::net::UnixStream::pair().unwrap();
        (a, b.into())
    }

    #[tokio::test]
    async fn hands_fd_to_the_agent_of_that_uid_only() {
        let reg = Arc::new(Registry::default());
        let alice = fake_agent(&reg, 1000).await;
        let bob = fake_agent(&reg, 1001).await;

        let (mut mine, theirs) = pair();
        reg.hand_off(
            1000,
            Secret("tok".into()),
            "192.0.2.1".into(),
            theirs,
            Duration::from_secs(1),
        )
        .await
        .unwrap();
        let (msg, fds) = alice
            .recv_msg::<DaemonToAgent>(MAX_PACKET)
            .await
            .unwrap()
            .unwrap();
        let DaemonToAgent::Connection { password, client } = msg;
        assert_eq!((password.0.as_str(), client.as_str()), ("tok", "192.0.2.1"));
        let mut s = std::os::unix::net::UnixStream::from(fds.into_iter().next().unwrap());
        mine.write_all(b"x").unwrap();
        let mut b = [0u8; 1];
        s.read_exact(&mut b).unwrap();

        // Bob's agent got nothing.
        let mut buf = [0u8; 8];
        assert!(
            tokio::time::timeout(Duration::from_millis(100), bob.recv(&mut buf))
                .await
                .is_err()
        );
    }

    #[tokio::test]
    async fn waits_for_a_late_agent_and_times_out_without_one() {
        let reg = Arc::new(Registry::default());
        let (_m, theirs) = pair();
        let r = reg
            .hand_off(
                1,
                Secret("t".into()),
                "c".into(),
                theirs,
                Duration::from_millis(50),
            )
            .await;
        assert!(r.is_err());

        let (_m, theirs) = pair();
        let reg2 = reg.clone();
        let pending = tokio::spawn(async move {
            reg2.hand_off(1, Secret("t".into()), "c".into(), theirs, Duration::from_secs(5))
                .await
        });
        tokio::time::sleep(Duration::from_millis(20)).await;
        let agent = fake_agent(&reg, 1).await;
        pending.await.unwrap().unwrap();
        assert!(
            agent
                .recv_msg::<DaemonToAgent>(MAX_PACKET)
                .await
                .unwrap()
                .is_some()
        );
    }

    #[tokio::test]
    async fn closed_agent_unregisters_and_newest_wins() {
        let reg = Arc::new(Registry::default());
        let old = fake_agent(&reg, 7).await;
        let new = fake_agent(&reg, 7).await;
        // The old connection is dropped by the daemon once replaced.
        let mut buf = [0u8; 8];
        assert_eq!(old.recv(&mut buf).await.unwrap().0, 0);
        let (_m, theirs) = pair();
        reg.hand_off(7, Secret("t".into()), "c".into(), theirs, Duration::from_secs(1))
            .await
            .unwrap();
        assert!(new.recv_msg::<DaemonToAgent>(MAX_PACKET).await.unwrap().is_some());
        drop(new);
        tokio::time::timeout(Duration::from_secs(5), async {
            while reg.is_registered(7) {
                tokio::time::sleep(Duration::from_millis(5)).await;
            }
        })
        .await
        .unwrap();
    }

    #[tokio::test]
    async fn wrong_protocol_version_is_refused() {
        let reg = Arc::new(Registry::default());
        let (ours, theirs) = SeqPacket::pair().unwrap();
        ours.send_msg(&AgentToDaemon::Hello { version: 999 }, None, MAX_PACKET)
            .await
            .unwrap();
        let r = reg
            .handle_agent(
                theirs,
                Peer {
                    uid: 5,
                    gid: 5,
                    pid: 1,
                },
            )
            .await;
        assert!(r.is_err());
        assert!(!reg.is_registered(5));
    }
}
