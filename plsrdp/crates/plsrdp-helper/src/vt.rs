//! Linux virtual terminals (`linux/vt.h`): which one is in front, switching, and the
//! switch lock plsrdp-guard holds the seat with (docs/spikes/S7.md).

#![allow(dead_code)] // shared by the binaries, each using part of it

use std::{
    fs::{File, OpenOptions},
    os::{fd::AsRawFd, unix::fs::OpenOptionsExt},
    time::{Duration, Instant},
};

use anyhow::{Context, bail};

const VT_OPENQRY: libc::c_ulong = 0x5600;
const VT_GETSTATE: libc::c_ulong = 0x5603;
const VT_ACTIVATE: libc::c_ulong = 0x5606;
const VT_LOCKSWITCH: libc::c_ulong = 0x560B;
const VT_UNLOCKSWITCH: libc::c_ulong = 0x560C;

#[repr(C)]
#[derive(Default)]
struct VtStat {
    v_active: libc::c_ushort,
    v_signal: libc::c_ushort,
    v_state: libc::c_ushort,
}

/// `/dev/tty0`, the console: asks about and switches VTs.
pub struct Console(File);

fn open_tty(path: &str) -> anyhow::Result<File> {
    OpenOptions::new()
        .read(true)
        .write(true)
        .custom_flags(libc::O_NOCTTY | libc::O_CLOEXEC)
        .open(path)
        .with_context(|| format!("opening {path}"))
}

impl Console {
    pub fn open() -> anyhow::Result<Self> {
        Ok(Console(open_tty("/dev/tty0")?))
    }

    fn ioctl(&self, req: libc::c_ulong, arg: libc::c_ulong, what: &str) -> anyhow::Result<()> {
        // SAFETY: the VT ioctls used here take an integer argument.
        let rc = unsafe { libc::ioctl(self.0.as_raw_fd(), req as _, arg) };
        if rc < 0 {
            return Err(std::io::Error::last_os_error()).context(what.to_string());
        }
        Ok(())
    }

    /// The VT in front.
    pub fn active(&self) -> anyhow::Result<u32> {
        let mut st = VtStat::default();
        // SAFETY: VT_GETSTATE fills a struct vt_stat.
        let rc = unsafe { libc::ioctl(self.0.as_raw_fd(), VT_GETSTATE as _, &mut st as *mut VtStat) };
        if rc < 0 {
            return Err(std::io::Error::last_os_error()).context("VT_GETSTATE");
        }
        Ok(u32::from(st.v_active))
    }

    /// The first VT nobody has open.
    pub fn free(&self) -> anyhow::Result<u32> {
        let mut n: libc::c_int = -1;
        // SAFETY: VT_OPENQRY writes one int.
        let rc = unsafe { libc::ioctl(self.0.as_raw_fd(), VT_OPENQRY as _, &mut n as *mut libc::c_int) };
        if rc < 0 || n < 1 {
            bail!("no free VT");
        }
        Ok(n as u32)
    }

    /// Ask for VT `n` to come to the front. Silently does nothing while switching is
    /// locked (the kernel's VT_ACTIVATE does not report it).
    pub fn activate(&self, n: u32) -> anyhow::Result<()> {
        self.ioctl(VT_ACTIVATE, n.into(), "VT_ACTIVATE")
    }

    /// Switch to VT `n` and wait (up to `timeout`) until it is in front.
    pub fn switch_to(&self, n: u32, timeout: Duration) -> anyhow::Result<bool> {
        self.activate(n)?;
        let until = Instant::now() + timeout;
        while self.active()? != n {
            if Instant::now() >= until {
                return Ok(false);
            }
            std::thread::sleep(Duration::from_millis(20));
        }
        Ok(true)
    }

    /// Refuse every VT switch, from the keyboard, `chvt` and logind alike. Global, and it
    /// stays when this process ends.
    pub fn lock_switching(&self) -> anyhow::Result<()> {
        self.ioctl(VT_LOCKSWITCH, 0, "VT_LOCKSWITCH")
    }

    pub fn unlock_switching(&self) -> anyhow::Result<()> {
        self.ioctl(VT_UNLOCKSWITCH, 0, "VT_UNLOCKSWITCH")
    }
}

/// One VT's terminal, for writing a screen and reading lines typed on it.
pub struct Tty {
    pub n: u32,
    file: File,
}

impl Tty {
    pub fn open(n: u32) -> anyhow::Result<Self> {
        Ok(Tty {
            n,
            file: open_tty(&format!("/dev/tty{n}"))?,
        })
    }

    pub fn fd(&self) -> std::os::fd::BorrowedFd<'_> {
        use std::os::fd::AsFd;
        self.file.as_fd()
    }

    pub fn write(&self, s: &str) {
        use std::io::Write;
        let _ = (&self.file).write_all(s.as_bytes());
    }

    /// Line input, echoed or not, with what was typed before now thrown away.
    pub fn set_input(&self, echo: bool) -> anyhow::Result<()> {
        let fd = self.file.as_raw_fd();
        // SAFETY: termios is plain data, filled by tcgetattr on a valid tty fd.
        unsafe {
            let mut t: libc::termios = std::mem::zeroed();
            if libc::tcgetattr(fd, &mut t) < 0 {
                return Err(std::io::Error::last_os_error()).context("tcgetattr");
            }
            t.c_lflag |= libc::ICANON | libc::ISIG;
            if echo {
                t.c_lflag |= libc::ECHO | libc::ECHOE | libc::ECHOK;
            } else {
                t.c_lflag &= !(libc::ECHO | libc::ECHOE | libc::ECHOK);
            }
            t.c_lflag &= !libc::ISIG; // ^C, ^Z, ^\ are just characters here
            t.c_iflag |= libc::ICRNL;
            if libc::tcsetattr(fd, libc::TCSAFLUSH, &t) < 0 {
                return Err(std::io::Error::last_os_error()).context("tcsetattr");
            }
        }
        Ok(())
    }

    /// Wait up to `timeout` for a line. `Ok(None)` when none came; the line without its
    /// newline, at most 1023 bytes of it.
    pub fn read_line(&self, timeout: Duration) -> anyhow::Result<Option<zeroize::Zeroizing<String>>> {
        use nix::poll::{PollFd, PollFlags, PollTimeout, poll};
        let mut fds = [PollFd::new(self.fd(), PollFlags::POLLIN)];
        let ms = PollTimeout::try_from(timeout.as_millis().min(60_000) as i32).unwrap_or(PollTimeout::NONE);
        match poll(&mut fds, ms) {
            Ok(0) | Err(nix::Error::EINTR) => return Ok(None),
            Ok(_) => {}
            Err(e) => return Err(e).context("poll"),
        }
        let mut buf = zeroize::Zeroizing::new([0u8; 1024]);
        // SAFETY: reading into our own buffer.
        let n = unsafe { libc::read(self.file.as_raw_fd(), buf.as_mut_ptr().cast(), buf.len()) };
        if n < 0 {
            let e = std::io::Error::last_os_error();
            if e.kind() == std::io::ErrorKind::Interrupted || e.kind() == std::io::ErrorKind::WouldBlock {
                return Ok(None);
            }
            return Err(e).context("reading the terminal");
        }
        let line = &buf[..n as usize];
        let line = line.strip_suffix(b"\n").unwrap_or(line);
        Ok(Some(zeroize::Zeroizing::new(
            String::from_utf8_lossy(line).into_owned(),
        )))
    }
}
