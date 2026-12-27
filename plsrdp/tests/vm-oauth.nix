# Logging in through an OAuth provider (services.plsrdp.oauth): only as a listed user of
# this machine, only with a code meant for this login, and from a real browser.
{
  name = "vm-oauth";
  enableOCR = true;

  nodes.server =
    { pkgs, ... }:
    let
      certs = pkgs.runCommand "oauth-provider-cert" { nativeBuildInputs = [ pkgs.openssl ]; } ''
        mkdir $out
        openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 36500 \
          -subj /CN=server -addext subjectAltName=DNS:server \
          -addext basicConstraints=critical,CA:FALSE \
          -keyout $out/key.pem -out $out/cert.pem
      '';
    in
    {
      imports = [ ./common.nix ];
      services.plsrdp = {
        # carol has no account here
        allowedUsers = [
          "alice"
          "carol"
        ];
        oauth = {
          enable = true;
          name = "Example";
          publicUrl = "https://server";
          issuer = "https://server:8443";
          authorizeUrl = "https://server:8443/authorize";
          tokenUrl = "https://server:8443/token";
        };
      };
      security.pki.certificateFiles = [ "${certs}/cert.pem" ];
      networking.firewall.allowedTCPPorts = [ 8443 ];
      systemd.services.oauth-provider = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 ${./oauth-provider.py} 8443 ${certs}/cert.pem ${certs}/key.pem /tmp/oauth-user";
      };
    };

  nodes.client =
    { pkgs, ... }:
    {
      users.users.tester = {
        isNormalUser = true;
        password = "tester";
      };
      services.cage = {
        enable = true;
        user = "tester";
        program = toString [
          "${pkgs.chromium}/bin/chromium"
          "--kiosk"
          "--no-first-run"
          "--no-default-browser-check"
          "--ignore-certificate-errors"
          "--password-store=basic"
          "--user-data-dir=/tmp/chromium"
          "https://server/"
        ];
      };
      fonts.packages = [ pkgs.dejavu_fonts ];
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci,xres=1280,yres=800" ];
      virtualisation.memorySize = 2048;
    };

  testScript = builtins.readFile ./lib.py + ''
    import base64
    import hashlib
    from urllib.parse import parse_qs, urlencode, urlsplit

    VERIFIER = "correct-verifier-" + "v" * 40
    NONCE = "the-nonce"


    def provider_user(user: str) -> None:
        """Who the provider says is logging in."""
        server.succeed(f"echo {user} > /tmp/oauth-user")


    def code_for(user: str) -> str:
        """Go through the provider as the page does; returns the authorization code."""
        provider_user(user)
        challenge = base64.urlsafe_b64encode(hashlib.sha256(VERIFIER.encode()).digest()).rstrip(b"=").decode()
        query = urlencode({
            "response_type": "code",
            "client_id": "plsrdp",
            "redirect_uri": "https://server/oauth/callback",
            "state": "state",
            "nonce": NONCE,
            "code_challenge": challenge,
            "code_challenge_method": "S256",
        })
        back = server.succeed(f"curl -sf -o /dev/null -w '%{{redirect_url}}' 'https://server:8443/authorize?{query}'")
        return parse_qs(urlsplit(back).query)["code"][0]


    def oauth_login(code: str, verifier: str = VERIFIER, nonce: str = NONCE) -> tuple[int, dict[str, Any]]:
        status = server.succeed(
            "curl -sk -o /tmp/oauth.json -w '%{http_code}' https://localhost/login/oauth"
            f" --data-urlencode code={shlex.quote(code)} --data-urlencode verifier={shlex.quote(verifier)}"
            f" --data-urlencode nonce={shlex.quote(nonce)} -d width=1280 -d height=800"
        )
        return int(status), json.loads(server.succeed("cat /tmp/oauth.json"))


    try:
        start_all()
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_unit("oauth-provider.service")
        server.wait_for_open_port(443)
        server.wait_for_open_port(8443)

        with subtest("users who are not listed, or do not exist here, are refused"):
            for user in ["bob", "carol", "mallory", "root", "plsrdp"]:
                code, body = oauth_login(code_for(user))
                assert code == 403 and body["error"] == "not_allowed", (user, code, body)
            code, body = oauth_login(code_for("alice@example.org"))
            assert code == 401 and body["error"] == "auth_failed", (code, body)
            assert user_sessions(server, "alice") == [] and user_sessions(server, "bob") == []
            # Those count as failed logins of this address.
            server.systemctl("restart plsrdpd.service")
            server.wait_for_open_port(443)

        with subtest("a code only works for the login it was made for"):
            for verifier, nonce in [("wrong-verifier-" + "v" * 40, NONCE), (VERIFIER, "other-nonce")]:
                code, body = oauth_login(code_for("alice"), verifier, nonce)
                assert code == 401 and body["error"] == "auth_failed", (code, body)
            code, body = oauth_login("made-up-code")
            assert code == 401, (code, body)
            code, body = oauth_login(code_for("alice"), "short")
            assert code == 400, (code, body)
            assert user_sessions(server, "alice") == []

        with subtest("an expired account is refused"):
            server.succeed("chage -E 1 alice")
            code, body = oauth_login(code_for("alice"))
            assert code == 403 and body["error"] == "account_unavailable", (code, body)
            server.succeed("chage -E -1 alice")

        with subtest("a provider that is down is not a failed login"):
            code_before = code_for("alice")
            server.systemctl("stop oauth-provider.service")
            code, body = oauth_login(code_before)
            assert code == 503 and body["error"] == "unavailable", (code, body)
            server.systemctl("start oauth-provider.service")
            server.wait_for_open_port(8443)

        with subtest("the browser logs in through the provider"):
            provider_user("alice")
            client.wait_for_unit("cage-tty1.service")
            client.systemctl("restart cage-tty1.service")
            client.wait_for_text("Username", timeout=120)
            client.sleep(2)  # the page asks for its login options after it shows the form
            client.screenshot("login-page")
            # From the user name past the password and the login button
            for _ in range(3):
                client.send_key("tab")
            client.send_key("ret")
            server.wait_until_succeeds("journalctl -u plsrdp-helper -o cat | grep -q 'started session .* for \"alice\"'", timeout=60)
            wait_for_plasma(server, "alice")
            wait_for_agent(server, "alice")
            server.wait_until_succeeds("journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q 'RDP connection from plsrdpd'", timeout=90)
            client.sleep(10)
            client.screenshot("remote-desktop")

        with subtest("logging in again reattaches, and a used code is worthless"):
            used = code_for("alice")
            code, body = oauth_login(used)
            assert code == 200 and body["username"] == "alice", (code, body)
            assert len(user_sessions(server, "alice")) == 1
            code, _ = oauth_login(used)
            assert code == 401, code

        with subtest("passwords still work"):
            code, _ = login(server, "alice", "alicepw")
            assert code == 200, code

        with subtest("secrets never reach the logs"):
            server.fail(f"journalctl -b | grep -F -e correct-verifier -e {used}")

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
