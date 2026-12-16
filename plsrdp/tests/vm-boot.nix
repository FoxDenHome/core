# The service comes up at boot and serves the login page before anyone logs in.
{
  name = "vm-boot";

  nodes.server =
    { lib, ... }:
    {
      imports = [ ./common.nix ];
      # The test harness gives root an empty password file, which wins over `password`.
      users.users.root.hashedPasswordFile = lib.mkForce null;
      users.users.root.password = "rootpw";
    };

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_unit("plsrdp-helper.socket")
        server.wait_for_open_port(443)

        page = server.succeed("curl -sSfk https://localhost/")
        assert "<title>plsrdp</title>" in page and 'src="/app.js"' in page, page
        # The web client is served, precompressed, with a strict CSP.
        headers = server.succeed("curl -sSfk -o /dev/null -D - -H 'Accept-Encoding: gzip' https://localhost/vendor/iron-remote-desktop-rdp.js")
        assert "content-encoding: gzip" in headers.lower(), headers
        assert "javascript" in headers.lower(), headers
        assert "default-src 'none'" in headers and "clipboard-read=(self)" in headers, headers
        server.succeed("curl -sSfk https://localhost/vendor/iron-remote-desktop.js | grep -q 'customElements.define(\"iron-remote-desktop\"'")
        server.succeed("curl -sSfk https://localhost/healthz | grep -qx ok")

        # The self-signed certificate is persisted with a private key only the daemon can read.
        server.succeed("test -s /var/lib/plsrdp/selfsigned.crt")
        server.succeed("stat -c '%U %a' /var/lib/plsrdp/selfsigned.key | grep -qx 'plsrdp 600'")

        # The daemon must not run as root.
        server.succeed("test \"$(ps -o user= -C plsrdpd)\" = plsrdp")

        # Pre-login: nobody has a session yet.
        assert sessions(server) == [], sessions(server)

        # allowedUsers is empty here, which allows everyone except root: root's correct
        # password is refused, and looks like a wrong one.
        code, body = login(server, "root", "rootpw")
        assert code == 401 and body["error"] == "auth_failed", (code, body)
        server.succeed("journalctl -u plsrdp-helper -o cat | grep -q 'uid 0.*may not log in'")
        assert sessions(server) == [], sessions(server)

        # A restart reuses the certificate instead of generating a new one.
        before = server.succeed("sha256sum /var/lib/plsrdp/selfsigned.crt")
        server.systemctl("restart plsrdpd.service")
        server.wait_for_open_port(443)
        assert before == server.succeed("sha256sum /var/lib/plsrdp/selfsigned.crt")
    finally:
        collect(server)
  '';
}
