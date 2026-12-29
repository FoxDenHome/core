//! Runs an nginx built with foxindex (`FOXINDEX_TEST_NGINX`, its binary) for the tests in
//! `tests/`: each starts its own on a free port, with a config and a directory to serve.
//! Without `FOXINDEX_TEST_NGINX` the tests skip (`nix build ./nix#foxindex.tests.nginx` sets it).

#![allow(clippy::must_use_candidate)] // test helpers, chained

use std::fmt::Write as _;
use std::fs;
use std::io::{Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicU16, Ordering};
use std::thread::sleep;
use std::time::{Duration, Instant};

fn nginx_binary_quiet() -> Option<PathBuf> {
    std::env::var_os("FOXINDEX_TEST_NGINX").map(PathBuf::from)
}

/// The nginx binary to test, if any.
#[must_use]
pub fn nginx_binary() -> Option<PathBuf> {
    let path = nginx_binary_quiet();
    if path.is_none() {
        eprintln!("FOXINDEX_TEST_NGINX is not set: skipping");
    }
    path
}

/// A port no other test of this run uses, free right now. (Port 0's would be handed to
/// the next test as soon as it's closed, before nginx binds it.)
fn free_port() -> u16 {
    static NEXT: AtomicU16 = AtomicU16::new(0);
    let base = 20_000 + u16::try_from(std::process::id() % 20_000).unwrap_or(0);
    loop {
        let port = base.wrapping_add(NEXT.fetch_add(1, Ordering::Relaxed)).max(1024);
        if TcpListener::bind(("127.0.0.1", port)).is_ok() {
            return port;
        }
    }
}

/// A scratch directory: `data/` is what nginx serves.
pub struct Site {
    dir: tempfile::TempDir,
    dynamic_modules: Option<PathBuf>,
}

impl Default for Site {
    fn default() -> Self {
        Self::new()
    }
}

impl Site {
    #[must_use]
    pub fn new() -> Self {
        let dynamic_modules = nginx_binary_quiet()
            .and_then(|bin| Some(bin.parent()?.parent()?.join("etc/nginx/dynamic-modules.conf")));
        let site = Self {
            dir: tempfile::tempdir().expect("a temporary directory"),
            dynamic_modules,
        };
        fs::create_dir(site.data()).expect("data/");
        site
    }

    #[must_use]
    pub fn path(&self) -> &Path {
        self.dir.path()
    }

    #[must_use]
    pub fn data(&self) -> PathBuf {
        self.path().join("data")
    }

    /// Writes a file under `data/`.
    pub fn file(&self, rel: &str, content: &[u8]) -> &Self {
        let path = self.data().join(rel);
        fs::create_dir_all(path.parent().expect("a parent")).expect("directories");
        fs::write(path, content).expect("a file");
        self
    }

    /// Writes a file beside `data/` (templates, keys), returning its path.
    pub fn aux(&self, rel: &str, content: &[u8]) -> PathBuf {
        let path = self.path().join(rel);
        fs::write(&path, content).expect("a file");
        path
    }

    fn config(&self, port: u16, server: &str) -> PathBuf {
        let dir = self.path().display();
        let mut conf = String::new();
        // A dynamic module (as nixpkgs builds it): nginx lists it here
        if let Some(modules) = self.dynamic_modules.as_ref().filter(|p| p.exists()) {
            let _ = writeln!(conf, "include {};", modules.display());
        }
        let _ = write!(
            conf,
            r"
daemon off;
master_process off;
worker_processes 1;
error_log {dir}/error.log info;
pid {dir}/nginx.pid;
events {{ worker_connections 64; }}
http {{
    access_log off;
    client_body_temp_path {dir}/client_body;
    proxy_temp_path {dir}/proxy;
    fastcgi_temp_path {dir}/fastcgi;
    uwsgi_temp_path {dir}/uwsgi;
    scgi_temp_path {dir}/scgi;
    default_type application/octet-stream;
    types {{ text/plain txt; text/html html; image/jpeg jpg; }}
    server {{
        listen 127.0.0.1:{port};
        server_name test.example;
        root {dir}/data;
        {server}
    }}
}}
"
        );
        self.aux("nginx.conf", conf.as_bytes())
    }

    /// `nginx -t` of a server block: whether it passes, and what nginx said.
    #[must_use]
    pub fn check(&self, nginx: &Path, server: &str) -> (bool, String) {
        let conf = self.config(free_port(), server);
        let out = Command::new(nginx)
            .arg("-t")
            .arg("-p")
            .arg(self.path())
            .arg("-e")
            .arg(self.path().join("error.log"))
            .arg("-c")
            .arg(conf)
            .output()
            .expect("nginx runs");
        (
            out.status.success(),
            String::from_utf8_lossy(&out.stderr).into_owned(),
        )
    }

    /// Starts nginx with a server block.
    #[must_use]
    pub fn start(&self, nginx: &Path, server: &str) -> Nginx {
        let port = free_port();
        let conf = self.config(port, server);
        let mut child = Command::new(nginx)
            .arg("-p")
            .arg(self.path())
            .arg("-e")
            .arg(self.path().join("error.log"))
            .arg("-c")
            .arg(conf)
            .stdin(Stdio::null())
            .spawn()
            .expect("nginx starts");
        let deadline = Instant::now() + Duration::from_secs(20);
        loop {
            // nginx writes it once it listens. Connecting instead could reach free_port's socket,
            // which a process another test is just starting holds until it execs.
            let pid = fs::read_to_string(self.path().join("nginx.pid")).unwrap_or_default();
            if pid.trim() == child.id().to_string() {
                break;
            }
            if let Ok(Some(status)) = child.try_wait() {
                let log = fs::read_to_string(self.path().join("error.log")).unwrap_or_default();
                panic!("nginx exited ({status}):\n{log}");
            }
            assert!(Instant::now() < deadline, "nginx doesn't listen");
            sleep(Duration::from_millis(20));
        }
        Nginx {
            child,
            port,
            log: self.path().join("error.log"),
        }
    }
}

/// A running nginx, stopped when dropped.
pub struct Nginx {
    child: Child,
    port: u16,
    log: PathBuf,
}

impl Drop for Nginx {
    fn drop(&mut self) {
        if std::thread::panicking() {
            eprintln!(
                "nginx's error log:\n{}",
                fs::read_to_string(&self.log).unwrap_or_default()
            );
        }
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

#[derive(Debug)]
pub struct Response {
    pub status: u16,
    /// Lowercased names
    pub headers: Vec<(String, String)>,
    pub body: Vec<u8>,
}

impl Response {
    #[must_use]
    pub fn header(&self, name: &str) -> Option<&str> {
        self.headers
            .iter()
            .find(|(n, _)| n == name)
            .map(|(_, v)| v.as_str())
    }

    #[must_use]
    pub fn text(&self) -> String {
        String::from_utf8_lossy(&self.body).into_owned()
    }
}

impl Nginx {
    /// An HTTP/1.0 request (`target` as sent: path and query).
    #[must_use]
    pub fn request(&self, method: &str, target: &str) -> Response {
        let mut stream = TcpStream::connect(("127.0.0.1", self.port)).expect("connects");
        let request =
            format!("{method} {target} HTTP/1.0\r\nHost: test.example\r\nContent-Length: 0\r\n\r\n");
        stream.write_all(request.as_bytes()).expect("sends");
        let mut raw = Vec::new();
        stream.read_to_end(&mut raw).expect("receives");
        let split = raw.windows(4).position(|w| w == b"\r\n\r\n").expect("a header");
        let head = String::from_utf8_lossy(&raw[..split]).into_owned();
        let mut lines = head.split("\r\n");
        let status = lines
            .next()
            .and_then(|l| l.split(' ').nth(1))
            .and_then(|s| s.parse().ok())
            .expect("a status line");
        let headers = lines
            .filter_map(|l| l.split_once(':'))
            .map(|(n, v)| (n.trim().to_ascii_lowercase(), v.trim().to_owned()))
            .collect();
        Response {
            status,
            headers,
            body: raw[split + 4..].to_vec(),
        }
    }

    #[must_use]
    pub fn get(&self, target: &str) -> Response {
        self.request("GET", target)
    }
}

/// The value of a string field in a flat JSON object.
#[must_use]
pub fn json_field(json: &str, name: &str) -> Option<String> {
    let start = json.find(&format!("\"{name}\":"))? + name.len() + 3;
    let rest = json[start..].trim_start();
    if let Some(s) = rest.strip_prefix('"') {
        Some(s[..s.find('"')?].to_owned())
    } else {
        Some(rest[..rest.find([',', '}'])?].to_owned())
    }
}
