//! Unix `SOCK_SEQPACKET` sockets for tokio, with file descriptor passing.
//!
//! Seqpacket keeps message boundaries, so one message is one packet and a passed fd
//! belongs to exactly the packet it arrived with. Used between plsrdpd and the agents.

use std::{
    io::{self, IoSlice, IoSliceMut},
    os::fd::{AsFd, AsRawFd, BorrowedFd, FromRawFd, OwnedFd, RawFd},
    path::Path,
};

use nix::sys::socket::{
    self, AddressFamily, Backlog, ControlMessage, ControlMessageOwned, MsgFlags, SockFlag, SockType,
    UnixAddr, sockopt::PeerCredentials,
};
use serde::{Serialize, de::DeserializeOwned};
use tokio::io::{Interest, unix::AsyncFd};

use crate::FrameError;

/// The most file descriptors accepted with one packet; extra ones are closed.
const MAX_FDS: usize = 4;

fn register(fd: OwnedFd) -> io::Result<AsyncFd<OwnedFd>> {
    // SAFETY: an OwnedFd stays open and keeps referring to the same file until dropped,
    // and the AsyncFd owns it for its whole life.
    unsafe { AsyncFd::register(fd) }.map_err(|e| e.into_parts().1)
}

fn new_socket() -> io::Result<OwnedFd> {
    Ok(socket::socket(
        AddressFamily::Unix,
        SockType::SeqPacket,
        SockFlag::SOCK_NONBLOCK | SockFlag::SOCK_CLOEXEC,
        None,
    )?)
}

/// Credentials of the process on the other end, as recorded by the kernel at connect/listen.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Peer {
    pub uid: u32,
    pub gid: u32,
    pub pid: i32,
}

fn peer_of(fd: &impl AsFd) -> io::Result<Peer> {
    let c = socket::getsockopt(fd, PeerCredentials)?;
    Ok(Peer {
        uid: c.uid(),
        gid: c.gid(),
        pid: c.pid(),
    })
}

pub struct SeqPacketListener {
    fd: AsyncFd<OwnedFd>,
}

impl SeqPacketListener {
    /// Bind and listen at `path`, replacing a stale socket file.
    pub fn bind(path: &Path) -> io::Result<Self> {
        let _ = std::fs::remove_file(path);
        let fd = new_socket()?;
        socket::bind(fd.as_raw_fd(), &UnixAddr::new(path)?)?;
        socket::listen(&fd, Backlog::new(64).map_err(io::Error::from)?)?;
        Ok(SeqPacketListener { fd: register(fd)? })
    }

    pub async fn accept(&self) -> io::Result<(SeqPacket, Peer)> {
        let fd = self
            .fd
            .async_io(Interest::READABLE, |l| {
                Ok(socket::accept4(
                    l,
                    SockFlag::SOCK_NONBLOCK | SockFlag::SOCK_CLOEXEC,
                )?)
            })
            .await?;
        let peer = peer_of(&fd)?;
        Ok((SeqPacket::from_nonblocking(fd)?, peer))
    }
}

pub struct SeqPacket {
    fd: AsyncFd<OwnedFd>,
}

impl SeqPacket {
    pub async fn connect(path: &Path) -> io::Result<Self> {
        let fd = new_socket()?;
        match socket::connect(fd.as_raw_fd(), &UnixAddr::new(path)?) {
            Ok(()) | Err(nix::Error::EINPROGRESS) | Err(nix::Error::EAGAIN) => {}
            Err(e) => return Err(e.into()),
        }
        let s = SeqPacket::from_nonblocking(fd)?;
        // Unix connects complete at once unless the backlog is full; wait if it was.
        s.fd.writable().await?.retain_ready();
        Ok(s)
    }

    /// A connected pair, for tests.
    pub fn pair() -> io::Result<(Self, Self)> {
        let (a, b) = socket::socketpair(
            AddressFamily::Unix,
            SockType::SeqPacket,
            None,
            SockFlag::SOCK_NONBLOCK | SockFlag::SOCK_CLOEXEC,
        )?;
        Ok((Self::from_nonblocking(a)?, Self::from_nonblocking(b)?))
    }

    fn from_nonblocking(fd: OwnedFd) -> io::Result<Self> {
        Ok(SeqPacket { fd: register(fd)? })
    }

    pub fn peer(&self) -> io::Result<Peer> {
        peer_of(self.fd.get_ref())
    }

    /// Send one packet, optionally carrying `fd`.
    pub async fn send(&self, data: &[u8], fd: Option<BorrowedFd<'_>>) -> io::Result<()> {
        let raw: Vec<RawFd> = fd.iter().map(|f| f.as_raw_fd()).collect();
        self.fd
            .async_io(Interest::WRITABLE, |s| {
                let cmsgs: &[ControlMessage] = if raw.is_empty() {
                    &[]
                } else {
                    &[ControlMessage::ScmRights(&raw)]
                };
                let n = socket::sendmsg::<()>(
                    s.as_raw_fd(),
                    &[IoSlice::new(data)],
                    cmsgs,
                    MsgFlags::MSG_NOSIGNAL,
                    None,
                )?;
                if n != data.len() {
                    return Err(io::Error::other("short seqpacket send"));
                }
                Ok(())
            })
            .await
    }

    /// Receive one packet into `buf`. Returns its length (0 at end of stream) and any fds
    /// that came with it. A packet larger than `buf` is an error, not silently truncated.
    pub async fn recv(&self, buf: &mut [u8]) -> io::Result<(usize, Vec<OwnedFd>)> {
        self.fd
            .async_io(Interest::READABLE, |s| {
                let mut cmsg = nix::cmsg_space!([RawFd; MAX_FDS]);
                let mut iov = [IoSliceMut::new(buf)];
                let msg = socket::recvmsg::<()>(
                    s.as_raw_fd(),
                    &mut iov,
                    Some(&mut cmsg),
                    MsgFlags::MSG_CMSG_CLOEXEC,
                )?;
                let mut fds = Vec::new();
                // Take ownership first, so every received fd is closed on any error below.
                if let Ok(cmsgs) = msg.cmsgs() {
                    for c in cmsgs {
                        if let ControlMessageOwned::ScmRights(raw) = c {
                            // SAFETY: the kernel just installed these fds in our table for us.
                            fds.extend(raw.into_iter().map(|r| unsafe { OwnedFd::from_raw_fd(r) }));
                        }
                    }
                }
                if msg.flags.intersects(MsgFlags::MSG_TRUNC | MsgFlags::MSG_CTRUNC) {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "seqpacket message or its fds were truncated",
                    ));
                }
                Ok((msg.bytes, fds))
            })
            .await
    }

    /// Send `msg` as one postcard-encoded packet, optionally with `fd`.
    pub async fn send_msg<T: Serialize>(
        &self,
        msg: &T,
        fd: Option<BorrowedFd<'_>>,
        limit: usize,
    ) -> Result<(), FrameError> {
        let buf = zeroize::Zeroizing::new(postcard::to_stdvec(msg)?);
        if buf.len() > limit {
            return Err(FrameError::TooLarge {
                len: buf.len(),
                limit,
            });
        }
        Ok(self.send(&buf, fd).await?)
    }

    /// Receive one message. `Ok(None)` at end of stream.
    pub async fn recv_msg<T: DeserializeOwned>(
        &self,
        limit: usize,
    ) -> Result<Option<(T, Vec<OwnedFd>)>, FrameError> {
        // One spare byte so an oversized packet shows up as truncation, not as a valid prefix.
        let mut buf = zeroize::Zeroizing::new(vec![0u8; limit + 1]);
        let (n, fds) = self.recv(&mut buf).await?;
        if n == 0 {
            return Ok(None);
        }
        if n > limit {
            return Err(FrameError::TooLarge { len: n, limit });
        }
        Ok(Some((postcard::from_bytes(&buf[..n])?, fds)))
    }
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};

    use super::*;

    #[tokio::test]
    async fn passes_fds_with_message_boundaries() {
        let (a, b) = SeqPacket::pair().unwrap();
        let (mut x, y) = std::os::unix::net::UnixStream::pair().unwrap();
        a.send(b"one", Some(y.as_fd())).await.unwrap();
        a.send(b"two", None).await.unwrap();
        drop(y);

        let mut buf = [0u8; 16];
        let (n, fds) = b.recv(&mut buf).await.unwrap();
        assert_eq!(&buf[..n], b"one");
        assert_eq!(fds.len(), 1);
        let (n, fds2) = b.recv(&mut buf).await.unwrap();
        assert_eq!(&buf[..n], b"two");
        assert!(fds2.is_empty());

        // The received fd is the other end of x.
        let mut y2 = std::os::unix::net::UnixStream::from(fds.into_iter().next().unwrap());
        x.write_all(b"ping").unwrap();
        let mut got = [0u8; 4];
        y2.read_exact(&mut got).unwrap();
        assert_eq!(&got, b"ping");

        drop(a);
        assert_eq!(b.recv(&mut buf).await.unwrap().0, 0, "EOF after the peer closes");
    }

    #[tokio::test]
    async fn oversized_packet_is_an_error() {
        let (a, b) = SeqPacket::pair().unwrap();
        a.send(&[1u8; 64], None).await.unwrap();
        let r: Result<Option<(u32, _)>, _> = b.recv_msg(16).await;
        assert!(r.is_err());
    }

    #[tokio::test]
    async fn listener_reports_peer_credentials() {
        let dir = std::env::temp_dir().join(format!("plsrdp-seqpacket-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("s.sock");
        let l = SeqPacketListener::bind(&path).unwrap();
        let (c, accepted) = tokio::join!(SeqPacket::connect(&path), l.accept());
        let c = c.unwrap();
        let (s, peer) = accepted.unwrap();
        let me = nix::unistd::getuid().as_raw();
        assert_eq!(peer.uid, me);
        assert_eq!(peer.pid, std::process::id() as i32);
        assert_eq!(c.peer().unwrap().uid, me);
        c.send_msg(&7u32, None, 16).await.unwrap();
        let (v, fds): (u32, _) = s.recv_msg(16).await.unwrap().unwrap();
        assert_eq!(v, 7);
        assert!(fds.is_empty());
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
