# foxIngress

Host-based HTTP(S) router. It can determine the target hostname (and route) connections using the following protocols.

For this, it does not need knowledge of any private keys, even for HTTPS and QUIC (which is the goal of this proxy)

- HTTP: **Host** header
- HTTPS: Client Hello **SNI**
- QUIC: Initial Packet **SNI**

By default it looks for a file called `config.yml` in the working directory, but this can be influenced with the `CONFIG_FILE` environment variable.

See [config.example.yml](config.example.yml) for an example config.

## Restarts

Under systemd, a restart doesn't close any connections. On `SIGTERM`, foxIngress
puts its listeners and all open connections into systemd's [file descriptor
store](https://systemd.io/FILE_DESCRIPTOR_STORE/) (queued in one Unix socket, as
systemd gets slow with thousands of descriptors) and exits, and the next
process takes them over. Meanwhile the sockets stay open: data waits in the
kernel's buffers and new clients in the listener's backlog, so all anyone sees
is a pause of as long as the restart takes. The old process doesn't live on.

- Connections in any state are handed over. If the hostname isn't known yet, that
  is the client's socket and what it sent so far; else both sockets and
  whatever was read from one, but not written to the other.
- QUIC flows keep their backend sockets, too.
- Open connections stay with the backend they have, even if the new config sends
  their hostname elsewhere, or nowhere. To close them, stop the service
  and start it again.
- If a listener's address changes, its TCP connections carry on, but its QUIC flows end.
- If the unit got a new network namespace, everything is dropped: the old
  sockets are of no use there.

The unit needs this (without it, a restart closes everything):

```ini
[Service]
Type=notify
NotifyAccess=main
FileDescriptorStoreMax=1
# At least two for each connection, and as many again during a handoff
LimitNOFILE=65536
```

It has to be a `systemctl restart`: `stop` followed by `start` empties the store.
If the format of the state changes (`stateVersion` in
[internal/handoff](internal/handoff)), the restart into that version closes
connections once.

## Testing

```sh
go test ./... -race
```

The end-to-end suite in [e2e](e2e) starts real listeners on ephemeral loopback
ports against a generated config and drives them with real clients, covering
all three protocols:

- **HTTP** and **HTTPS** talk to real origin servers. The HTTPS tests complete
  a genuine TLS handshake at the backend, which is what proves the sniffed
  ClientHello was replayed byte for byte.
- **QUIC** substitutes a trivial line-based host sniffer for the Client Initial
  Packet parser, via `udp.RegisterSniffer`. The tests cover foxIngress's own
  demultiplexing, forwarding and flow lifetime rather than re-testing
  `clienthellod`.

The harness lives in [internal/testenv](internal/testenv). It decodes the PROXY
protocol with its own independent implementation, so the header format is
genuinely verified rather than round-tripped through the code that wrote it.

Licensed under the AGPL v3 (see [LICENSE.md](LICENSE.md))

nix builds it as `nix/packages/foxingress` (part of [FoxDen/core](../README.md)).
