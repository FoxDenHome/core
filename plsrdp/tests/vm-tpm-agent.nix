# ssh-tpm-agent in the remote session can use the (software) TPM.
{
  name = "vm-tpm-agent";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        code, body = login(server, "alice", "alicepw")
        assert code == 200, (code, body)
        # The whole session, so the environment is final: once Plasma has exported a display
        # to the user manager, ssh-tpm-keygen asks via askpass instead of stdin (it failed
        # with "exec: no command" when it raced Plasma's startup).
        wait_for_plasma(server, "alice")
        server.wait_until_succeeds("systemctl --user -M alice@ is-active ssh-tpm-agent.service", timeout=60)

        with subtest("a TPM-sealed key is created and served by the session's agent"):
            # An empty -N counts as "not given"; answer both passphrase prompts with empty lines.
            status, out = in_session(server, "alice", "printf '\\n\\n' | env -u DISPLAY -u WAYLAND_DISPLAY SSH_ASKPASS_REQUIRE=never ssh-tpm-keygen -f ~/.ssh/id_ecdsa 2>&1", check=False)
            assert status == 0, out
            server.succeed("test -s /home/alice/.ssh/id_ecdsa.tpm")
            server.succeed("systemctl --user -M alice@ restart ssh-tpm-agent.service")
            keys = in_session(server, "alice", "SSH_AUTH_SOCK=$XDG_RUNTIME_DIR/ssh-tpm-agent.sock ssh-add -l")
            save("ssh-add-l.txt", keys)
            assert "ECDSA" in keys, keys
            pub = server.succeed("cut -d' ' -f2 /home/alice/.ssh/id_ecdsa.pub").strip()
            listed = in_session(server, "alice", "SSH_AUTH_SOCK=$XDG_RUNTIME_DIR/ssh-tpm-agent.sock ssh-add -L")
            assert pub in listed, (pub, listed)
    finally:
        collect(server)
  '';
}
