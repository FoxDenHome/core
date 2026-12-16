use std::{
    fs,
    io::Write,
    os::unix::fs::OpenOptionsExt,
    path::{Path, PathBuf},
};

use anyhow::Context;

/// Return paths to a self-signed certificate and key in `dir`, generating them on first use.
pub fn ensure_self_signed(dir: &Path) -> anyhow::Result<(PathBuf, PathBuf)> {
    let cert = dir.join("selfsigned.crt");
    let key = dir.join("selfsigned.key");
    if cert.exists() && key.exists() {
        return Ok((cert, key));
    }
    fs::create_dir_all(dir).with_context(|| format!("creating {}", dir.display()))?;

    let host = kernel_hostname().unwrap_or_else(|| "localhost".into());
    let mut names = vec![host.clone(), "localhost".to_string()];
    names.dedup();
    let generated = rcgen::generate_simple_self_signed(names).context("generating certificate")?;

    write_private(&key, generated.signing_key.serialize_pem().as_bytes())?;
    fs::write(&cert, generated.cert.pem()).with_context(|| format!("writing {}", cert.display()))?;
    tracing::info!(cert = %cert.display(), %host, "generated self-signed certificate");
    Ok((cert, key))
}

/// DER of the first (leaf) certificate in a PEM chain.
pub fn leaf_der(cert: &Path) -> anyhow::Result<Vec<u8>> {
    use rustls::pki_types::{CertificateDer, pem::PemObject};
    let first = CertificateDer::pem_file_iter(cert)
        .with_context(|| format!("reading {}", cert.display()))?
        .next()
        .with_context(|| format!("no certificate in {}", cert.display()))?
        .with_context(|| format!("parsing {}", cert.display()))?;
    Ok(first.to_vec())
}

fn write_private(path: &Path, data: &[u8]) -> anyhow::Result<()> {
    let tmp = path.with_extension("tmp");
    let mut f = fs::OpenOptions::new()
        .write(true)
        .create(true)
        .truncate(true)
        .mode(0o600)
        .open(&tmp)
        .with_context(|| format!("creating {}", tmp.display()))?;
    f.write_all(data)?;
    f.sync_all()?;
    fs::rename(&tmp, path).with_context(|| format!("writing {}", path.display()))
}

fn kernel_hostname() -> Option<String> {
    fs::read_to_string("/proc/sys/kernel/hostname")
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    #[test]
    fn generates_once_with_private_key_mode() {
        let dir = std::env::temp_dir().join(format!("plsrdp-tls-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let (c, k) = ensure_self_signed(&dir).unwrap();
        let first = fs::read(&c).unwrap();
        assert_eq!(fs::metadata(&k).unwrap().permissions().mode() & 0o777, 0o600);
        let (c2, _) = ensure_self_signed(&dir).unwrap();
        assert_eq!(
            fs::read(c2).unwrap(),
            first,
            "certificate must not be regenerated"
        );
        let der = leaf_der(&c).unwrap();
        assert_eq!(der[0], 0x30, "DER SEQUENCE");
        fs::remove_dir_all(&dir).unwrap();
    }
}
