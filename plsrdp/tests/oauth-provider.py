"""A minimal OpenID Connect provider for vm-oauth: everyone who comes to /authorize is
logged in as the user named in USER_FILE. Usage: oauth-provider.py PORT CERT KEY USER_FILE
"""

import base64
import hashlib
import json
import secrets
import ssl
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlencode, urlsplit

PORT, CERT, KEY, USER_FILE = int(sys.argv[1]), sys.argv[2], sys.argv[3], Path(sys.argv[4])
ISSUER = f"https://server:{PORT}"

# The authorization request each unredeemed code was issued for
codes: dict[str, dict[str, str]] = {}


def b64(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def fields(query: str) -> dict[str, str]:
    return {k: v[0] for k, v in parse_qs(query).items()}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        url = urlsplit(self.path)
        request = fields(url.query)
        if url.path != "/authorize" or request.get("code_challenge_method") != "S256":
            self.send_error(400)
            return
        code = secrets.token_urlsafe(700)  # about as long as Kanidm's
        codes[code] = request
        self.send_response(302)
        back = urlencode({"code": code, "state": request["state"]})
        self.send_header("Location", f"{request['redirect_uri']}?{back}")
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self) -> None:
        form = fields(self.rfile.read(int(self.headers["Content-Length"])).decode())
        request = codes.pop(form.get("code", ""), None)
        challenge = b64(hashlib.sha256(form.get("code_verifier", "").encode()).digest())
        if (
            self.path != "/token"
            or request is None
            or form.get("grant_type") != "authorization_code"
            or challenge != request["code_challenge"]
            or any(form.get(k) != request[k] for k in ("client_id", "redirect_uri"))
        ):
            self.reply(400, {"error": "invalid_grant"})
            return
        claims = {
            "iss": ISSUER,
            "aud": request["client_id"],
            "exp": int(time.time()) + 60,
            "nonce": request["nonce"],
            "preferred_username": USER_FILE.read_text().strip(),
        }
        token = ".".join([b64(b'{"alg":"ES256"}'), b64(json.dumps(claims).encode()), b64(b"signature")])
        self.reply(200, {"access_token": "x", "token_type": "Bearer", "id_token": token})

    def reply(self, status: int, body: dict[str, str]) -> None:
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_request(self, code: int | str = "-", size: int | str = "-") -> None:
        """Quiet: the path holds codes, and the test greps the journal for them."""


def main() -> None:
    server = ThreadingHTTPServer(("", PORT), Handler)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(CERT, KEY)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


main()
