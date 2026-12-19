//! What kind of session the agent runs in, from logind's state files (`/run/systemd`),
//! not from the environment: a user manager outlives a session, and its environment
//! still carries a remote session's variables when the user next logs in at the machine.

use std::collections::HashMap;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Kind {
    /// A plsrdp session on KWin's virtual backend (no seat).
    Virtual,
    /// A session on the machine's seat (from the display manager, or a plsrdp seat
    /// session): streamed through a virtual output while plsrdp-guard holds the seat.
    Seat { session: String },
    /// Anything else (another remote desktop, no graphical session).
    Other,
}

fn parse(text: &str) -> HashMap<&str, &str> {
    text.lines().filter_map(|l| l.split_once('=')).collect()
}

fn read(path: &str) -> Option<String> {
    std::fs::read_to_string(path).ok()
}

fn kind_of(user_file: &str, session_file: impl Fn(&str) -> Option<String>) -> Kind {
    let user = parse(user_file);
    let Some(id) = user.get("DISPLAY").filter(|d| !d.is_empty()) else {
        return Kind::Other;
    };
    let Some(text) = session_file(id) else {
        return Kind::Other;
    };
    let s = parse(&text);
    let seat = s.get("SEAT").copied().unwrap_or_default();
    match (s.get("SERVICE").copied(), seat) {
        (_, seat) if !seat.is_empty() => Kind::Seat {
            session: id.to_string(),
        },
        (Some("plsrdp"), _) => Kind::Virtual,
        _ => Kind::Other,
    }
}

/// The kind of the user's graphical session (logind's "display" session).
pub fn detect(uid: u32) -> Kind {
    let Some(user) = read(&format!("/run/systemd/users/{uid}")) else {
        return Kind::Other;
    };
    kind_of(&user, |id| read(&format!("/run/systemd/sessions/{id}")))
}

/// Whether the session is in front on its seat; `None` once it is gone.
pub fn active(session: &str) -> Option<bool> {
    let text = read(&format!("/run/systemd/sessions/{session}"))?;
    Some(parse(&text).get("ACTIVE") == Some(&"1"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sessions(id: &str) -> Option<String> {
        match id {
            "3" => Some("SERVICE=plsrdp\nTYPE=wayland\nACTIVE=0\n".into()),
            "4" => Some("SERVICE=plsrdp\nSEAT=seat0\nVTNR=2\nACTIVE=0\n".into()),
            "5" => Some("SERVICE=sddm-autologin\nSEAT=seat0\nVTNR=1\nACTIVE=1\n".into()),
            "6" => Some("SERVICE=sshd\nTYPE=tty\n".into()),
            _ => None,
        }
    }

    #[test]
    fn kinds() {
        assert_eq!(kind_of("NAME=a\nDISPLAY=3\n", sessions), Kind::Virtual);
        assert_eq!(
            kind_of("DISPLAY=4\n", sessions),
            Kind::Seat { session: "4".into() }
        );
        assert_eq!(
            kind_of("DISPLAY=5\n", sessions),
            Kind::Seat { session: "5".into() }
        );
        assert_eq!(kind_of("DISPLAY=6\n", sessions), Kind::Other);
        assert_eq!(kind_of("DISPLAY=9\n", sessions), Kind::Other);
        assert_eq!(kind_of("NAME=a\n", sessions), Kind::Other);
        assert_eq!(kind_of("DISPLAY=\n", sessions), Kind::Other);
    }
}
