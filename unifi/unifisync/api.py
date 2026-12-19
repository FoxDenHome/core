"""Minimal UniFi Network client, local only.

It logs in to the console itself (/api/auth/login) as a local admin
(UNIFI_USERNAME/UNIFI_PASSWORD) and uses that session with the APIs the
Network web UI uses:

  classic  /proxy/network/api/s/<site>/...          networks, DHCP
           reservations, port forwards, static routes
  v2       /proxy/network/v2/api/site/<site>/...    firewall zones and
           policies, static DNS, WireGuard peers

Never the official integration API (/proxy/network/integration/v1): it only
takes API keys, never a session, and API keys need the console signed in to
a UI.com account. This has to work with the internet down.

The console has a Let's Encrypt certificate for router.foxden.network, so
with UNIFI_HOST=router.foxden.network the system CAs verify it. UNIFI_CERT_SHA256
pins a certificate instead (the SHA-256 of the DER certificate, as
`openssl x509 -fingerprint -sha256` prints it), for a self-signed one or an
IP: it breaks on every renewal.
"""

import hashlib
import http.client
import json
import ssl
from os import environ
from typing import Any, Protocol

CLASSIC = "/proxy/network/api/s"
CLASSIC_V2 = "/proxy/network/v2/api/site"


class ApiError(RuntimeError):
    def __init__(self, message: str, status: int = 0) -> None:
        super().__init__(message)
        self.status = status


def _fingerprint(value: str) -> bytes:
    return bytes.fromhex(value.replace(":", "").strip())


class _PinnedConnection(http.client.HTTPSConnection):
    """Checks the server certificate's SHA-256 instead of its chain"""

    def __init__(self, host: str, pin: bytes, timeout: float) -> None:
        context = ssl.create_default_context()
        context.check_hostname = False
        context.verify_mode = ssl.CERT_NONE
        super().__init__(host, context=context, timeout=timeout)
        self.pin = pin

    def connect(self) -> None:
        super().connect()
        assert isinstance(self.sock, ssl.SSLSocket)
        cert = self.sock.getpeercert(binary_form=True) or b""
        if hashlib.sha256(cert).digest() != self.pin:
            self.close()
            raise ApiError(f"{self.host} certificate does not match UNIFI_CERT_SHA256")


class Console(Protocol):
    """The console's APIs the sections use: Client, or a fake in the tests"""

    def classic(self, method: str, endpoint: str, body: Any = None) -> list[Any]: ...

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any: ...


class Client:
    def __init__(
        self,
        host: str,
        username: str,
        password: str,
        site: str = "default",
        cert_sha256: str | None = None,
        timeout: float = 30,
    ) -> None:
        self.host = host
        self.username = username
        self.password = password
        self.site = site
        self.timeout = timeout
        self._pin = _fingerprint(cert_sha256) if cert_sha256 else None
        self._conn: http.client.HTTPSConnection | None = None
        self._session: dict[str, str] | None = None

    @classmethod
    def from_env(cls) -> "Client":
        try:
            host = environ["UNIFI_HOST"]
            username = environ["UNIFI_USERNAME"]
            password = environ["UNIFI_PASSWORD"]
        except KeyError as e:
            raise ApiError(f"{e.args[0]} is not set") from None
        return cls(
            host,
            username,
            password,
            site=environ.get("UNIFI_SITE", "default"),
            cert_sha256=environ.get("UNIFI_CERT_SHA256") or None,
        )

    # Transport

    def _connection(self) -> http.client.HTTPSConnection:
        if self._conn is None:
            if self._pin is not None:
                self._conn = _PinnedConnection(self.host, self._pin, self.timeout)
            else:
                self._conn = http.client.HTTPSConnection(
                    self.host, timeout=self.timeout
                )
        return self._conn

    def _send(
        self, method: str, path: str, body: Any, headers: dict[str, str]
    ) -> tuple[int, http.client.HTTPMessage, bytes]:
        data = None if body is None else json.dumps(body).encode()
        headers = {
            "Accept": "application/json",
            "User-Agent": "foxden-unifi",
            **headers,
        }
        if data is not None:
            headers["Content-Type"] = "application/json"
        # A kept-alive connection the console already closed fails on first use
        for attempt in range(2):
            conn = self._connection()
            try:
                conn.request(method, path, body=data, headers=headers)
                res = conn.getresponse()
                return res.status, res.headers, res.read()
            except (
                http.client.RemoteDisconnected,
                BrokenPipeError,
                ConnectionResetError,
            ):
                conn.close()
                self._conn = None
                if attempt == 1:
                    raise
        raise AssertionError("unreachable")

    def _request(self, method: str, path: str, body: Any = None) -> Any:
        fresh = self._session is None
        status, headers, raw = self._send(method, path, body, self._auth_headers())
        if status == 401 and not fresh:
            # Session expired mid-run
            self._session = None
            status, headers, raw = self._send(method, path, body, self._auth_headers())
        self._update_csrf(headers)
        if status >= 400:
            text = raw.decode(errors="replace")[:2000]
            raise ApiError(f"{method} {path}: HTTP {status}: {text}", status)
        if not raw:
            return None
        return json.loads(raw)

    def _auth_headers(self) -> dict[str, str]:
        if self._session is None:
            self._login()
        assert self._session is not None
        return self._session

    def _update_csrf(self, headers: http.client.HTTPMessage) -> None:
        """UniFi OS rotates the CSRF token, writes need the latest"""
        csrf = headers.get("X-Updated-CSRF-Token")
        if csrf and self._session is not None:
            self._session["X-CSRF-Token"] = csrf

    def _login(self) -> None:
        status, headers, _ = self._send(
            "POST",
            "/api/auth/login",
            {"username": self.username, "password": self.password, "remember": False},
            {},
        )
        if status >= 400:
            raise ApiError(f"UniFi login failed: HTTP {status}", status)
        cookies = [
            c.split(";", 1)[0]
            for c in headers.get_all("Set-Cookie") or []
            if c.startswith("TOKEN=")
        ]
        if not cookies:
            raise ApiError("UniFi login returned no TOKEN cookie")
        session = {"Cookie": cookies[0]}
        csrf = headers.get("X-Updated-CSRF-Token") or headers.get("X-CSRF-Token")
        if csrf:
            session["X-CSRF-Token"] = csrf
        self._session = session

    # APIs

    def classic(self, method: str, endpoint: str, body: Any = None) -> list[Any]:
        """<method> /api/s/<site>/<endpoint>, returns its data list"""
        res = self._request(method, f"{CLASSIC}/{self.site}/{endpoint}", body)
        meta = (res or {}).get("meta", {})
        if meta.get("rc", "ok") != "ok":
            raise ApiError(f"{method} {endpoint}: {meta.get('msg') or meta}")
        data: list[Any] = (res or {}).get("data", [])
        return data

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any:
        """<method> /v2/api/site/<site>/<endpoint>, plain JSON without the
        classic API's meta wrapper"""
        return self._request(method, f"{CLASSIC_V2}/{self.site}/{endpoint}", body)
