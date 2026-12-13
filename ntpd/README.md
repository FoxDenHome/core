# foxden-ntpd

NTP server for the UniFi console (Dream Machine Pro Max). UniFi OS only has an
NTP client (`systemd-timesyncd`, which keeps the console's clock from tinytime),
but DHCP hands out each VLAN's gateway address as NTP server, as on the
MikroTik routers. This answers there.

It doesn't discipline the clock, it hands it out (RFC 5905 server mode, client
requests only) and vouches for it:

- Every `poll` (64s) it queries the `upstreams` in order (tinytime first, then
  public servers) and takes the first that is synchronized and agrees with
  the system clock within `max_offset` (100ms). Clients see stratum
  upstream + 1, its address as reference ID, and root delay and dispersion
  from it plus what was measured.
- Without such an answer for `max_age` (10m), or while the kernel says the
  clock is unsynchronized (`adjtimex`), it answers with leap indicator 3 and
  stratum 16, so clients ignore it.

It binds each address in `listen` with `IP_FREEBIND`, so it can start before
UniFi has brought the bridges up. Standard library only.

nix (`nix/modules/lib/udm.nix`) builds it as a static arm64 binary with its
config (every VLAN's gateway address from `routers.nix`, not the WAN) and
`unifi/unifi.py apply --only apps` deploys it. Unlike the other apps it runs
in the console's own network namespace, which is where those addresses are.

```sh
make test
```
