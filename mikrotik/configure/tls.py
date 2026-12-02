"""TLS context for HTTPS calls (container registries).

Python builds that bring their own OpenSSL (uv's, which configure.py runs on)
look for CAs where NixOS has none, so also load the system bundle from
wherever it is. Same as dns/dnssync/tls.py.
"""

import os
import ssl

CA_BUNDLES = [
    os.environ.get("SSL_CERT_FILE", ""),
    os.environ.get("NIX_SSL_CERT_FILE", ""),
    "/etc/ssl/certs/ca-certificates.crt",  # NixOS, Debian
    "/etc/pki/tls/certs/ca-bundle.crt",  # Fedora
    "/etc/ssl/cert.pem",  # Alpine, macOS
]


def make_context() -> ssl.SSLContext:
    context = ssl.create_default_context()
    for path in CA_BUNDLES:
        if path and os.path.isfile(path):
            context.load_verify_locations(cafile=path)
            break
    return context


CONTEXT = make_context()
