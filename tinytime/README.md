# tinytime

A spike for replacing [ntpi](https://git.foxden.network/FoxDen/ntpi) (CM4 running
Alpine with gpsd, chrony, ts2phc and ptp4l) with a single ESP32-P4 board with
Ethernet and PoE. It serves:

- **NTP** (stratum 1) on UDP 123, over IPv4 and IPv6, on every interface.
- **PTP** as a grandmaster, using the EMAC's hardware timestamps, on a tagged VLAN.
- **Prometheus metrics** on `http://<host>/metrics`.
- **Status detail** as JSON on `http://<host>/status`, for the rack dashboard in
  FoxDen/core (see [Monitoring](#monitoring)).
- **Control panel** on `http://<host>/`: live state, and receiver survey-in and
  timing-mode controls (see [Control panel](#control-panel)).

> **Status: runs on a Waveshare ESP32-P4-WIFI6-POE-ETH with a NEO-M8T Pi HAT.**
> Locks within about 20 s of boot. With the previous GPTimer capture it held the
> PHC within ±200 ns of PPS (standard deviation about 67 ns); the hardware
> capture below has not been measured yet.

## How it works

```
GPS NMEA (I2C)  --> gps.c --RMC--> pps.c <--GPS PPS + PHC PPS (MCPWM capture)
                                     |
                         disciplines the EMAC PTP clock (TAI)
                                     |
              +----------------------+-----------------+
         ntp_server.c            ptp_gm.c          metrics.c
```

- `pps.c` does ts2phc's job. The offset is measured in hardware: two channels
  of one MCPWM capture timer (160 MHz, 6.25 ns) latch the GPS PPS edge and the
  EMAC's own PPS output, which pulses at the PHC's second rollover and is looped
  back through a spare pin. The difference of the two counts is the PHC's offset;
  no software read of the PHC is involved. The receiver's quantization error
  (UBX-TIM-TP qErr) corrects each edge for its sawtooth. The RMC sentence that
  follows labels the edge with its UTC second. A PI servo steers the PHC
  frequency, and offsets over 1 ms step the clock. The PHC runs on TAI.
- `ntp_server.c` answers from the PHC (TAI minus `TT_UTC_TAI_OFFSET`). It drops
  requests until the clock is locked. The receive timestamp is the EMAC's hardware
  timestamp of the request's frame, which `eth.c` records on its way to lwIP; the
  transmit timestamp is read in software just before the reply is sent. Each address has
  its own socket, so a reply always comes from the address the client asked.
- `ptp_gm.c` runs Espressif's port of the NuttX `ptpd` (vendored in
  `components/ptpd`, with patches listed in its README) as a server-only grandmaster,
  starting at the first lock.

## Hardware

- **ESP32-P4** board with the internal EMAC and an RMII PHY. Other ESP32 chips
  have no PTP support in ESP-IDF.
  - The defaults match Espressif's P4 reference wiring: IP101 PHY at address 1,
    MDC 31, MDIO 52, PHY reset 51, REF_CLK input on 50, RMII data on 28–30
    and 34/35/49. Boards that differ need `pio run -t menuconfig`, under
    *tinytime → Ethernet*.
  - Addressing matches ntpi: untagged 10.1.0.123/16 (gateway and DNS 10.1.0.1) plus
    `fd2c:f4cb:63be:1::7b`, and 802.1Q VLAN 2 with 10.2.0.123/16 plus
    `fd2c:f4cb:63be:2::7b`, all static, with SLAAC on both. Each interface has its
    own gateway for both IPv4 and IPv6 (`fd2c:f4cb:63be:1::1` and `fd2c:f4cb:63be:2::1`;
    RAs are not relied on for IPv6), and replies leave through the interface that
    owns their source address. PTP runs only on the VLAN.
    NTP and metrics answer on both. Set the VLAN ID to 0 to run everything, PTP
    included, untagged on one interface. The switch port needs the untagged network
    as its native VLAN and the PTP VLAN tagged.
  - Chip revision v3.0 or later: PPS capture needs the EMAC's PPS output. The boot
    log prints the revision.
- **u-blox GPS receiver** with 3.3 V PPS, connected over **I2C (DDC)**, for example
  a NEO-M8T Raspberry Pi HAT. NMEA is read over I2C, and UBX commands can be sent
  back (`tt_gps_send_ubx`). The receiver needs RMC and GGA at 1 Hz on its I2C
  port (the u-blox default), stationary model and survey-in, configured once and saved.
  - Default wiring, matching the Pi header of the Waveshare ESP32-P4-WIFI6-POE-ETH:
    SDA → GPIO7 (Pi pin 3), SCL → GPIO8 (Pi pin 5), PPS → GPIO22 (Pi pin 12, BCM18).
    Change these under *tinytime → GPS*.
  - The EMAC drives the PTP clock's PPS on `CONFIG_TT_PHC_PPS_GPIO` (default
    GPIO23), which the capture timer reads back. The pin must be free: nothing
    else may drive it. It doubles as a scope test point.
  - On that board the Pi header's UART pins (8/10) are GPIO37/38, which are wired
    straight to the CH343 USB console. A HAT's UART is therefore unusable, and the
    console output reaches the receiver's RX pin. At startup tinytime switches off the
    receiver's UART1 in RAM with UBX-CFG-PRT (`CONFIG_TT_GPS_DISABLE_UART`). The
    receiver still sees ROM boot output at power-on, before that command is sent.
    Saving the same setting to the receiver's flash avoids that too.

## Build and flash

```sh
pio run -e p4
pio run -e p4 -t upload
pio device monitor
pio run -e p4 -t menuconfig    # pins, addresses, VLAN, servo gains, ptpd settings
```

The build needs `esbuild` on `PATH` for the control panel's script, which is
TypeScript (`src/panel.ts`, type-checked with `tsc -p .`): run it in
`nix shell nixpkgs#esbuild nixpkgs#typescript`. It is inlined into `src/panel.html`
in place of its `<script src="panel.js">`.

The first flash, and any change to `partitions.csv`, has to go over USB. After that,
updates can go over the network (below).

## OTA updates and CI

The firmware takes updates on its HTTP port (`src/ota.c`), with two app slots and
rollback: a new image that crashes, or hangs for 5 minutes, before Ethernet and HTTP
come up is replaced by the previous one at the next boot.

Uploads are authenticated with a password that never crosses the network. The device
hands out a single-use nonce, and the client signs the nonce and the image's SHA-256
with HMAC-SHA256. The password is compiled in from `TT_OTA_PASSWORD` and saved to NVS,
so a build without it (for example a local USB flash) keeps the last one. A device
that has never had one refuses OTA.

```sh
TT_OTA_PASSWORD=... pio run -e p4
TT_OTA_PASSWORD=... tools/ota.py 10.2.0.123      # waits for /metrics to show the new version
```

The version is the commit of FoxDen/core (`git describe --always --dirty`), in
`tinytime_build_info` on `/metrics`. CMake reads it when it configures, so local builds
can show a stale version until `.pio/build` is removed.

CI (`.forgejo/workflows/tinytime.yml` in core) builds `p4` on every PR and push that
touches `tinytime/`. On `main` it rebuilds `p4` with the `TT_OTA_PASSWORD` secret and
flashes it over OTA. The firewall rule that lets the runners reach the device is
`ci-deploy-tinytime` (`nix/systems/x86_64-linux/landevices/ci-firewall.nix`).

## Monitoring

`/metrics` has only series with a fixed set of labels: clock and servo state, PPS
offset statistics over the last 64 s, GNSS aggregates (satellites per constellation,
DOP, time accuracy, PPS quantization error, antenna, jamming, survey-in, leap
seconds), NTP counters (including replies by hardware or software receive
timestamp) and PTP message counters by type.

`/status` returns one JSON document with the detail that would add a Prometheus
series per satellite or per client address:

- `clock`: lock state, last offset, frequency correction, servo integral.
- `sources`: like chrony's `sources` and `sourcestats`. `PPS` is the PTP clock's
  offset at each edge, `PPS_raw` the same without the qErr correction (to check
  its sign, `CONFIG_TT_PPS_QERR_SIGN`), `NMEA` is how long after the edge its RMC
  sentence arrived.
  Each has an 8-bit `reach` register, the age of its last sample, and mean, standard
  deviation, RMS, min and max over the last 64 samples. `history_ns` lists the PPS
  offsets themselves, oldest first.
- `gnss`: every satellite in view from UBX-NAV-SAT (constellation, signal in dB-Hz,
  elevation, azimuth, used, quality, health, residual), plus NAV-DOP, NAV-CLOCK,
  TIM-TP, MON-HW, TIM-SVIN (with the surveyed position's accuracy), NAV-TIMELS and
  CFG-TMODE2 (`timing_mode`), and the receiver's answer to the last configuration
  command (`last_config`). Each part has an `age_s`. The receiver is
  polled for these after every RMC; a part the receiver doesn't answer is left out.
- `ntp`: counters, and up to 64 clients by address, like chrony's `clients`:
  version, poll, requests, requests dropped while unlocked, first and last seen. The
  longest-idle client makes room for a new one.
- `ptp`: the announced dataset, messages sent and received by type, clients by the
  port identity of their Delay_Req, and any other clock announcing in the domain.

Ages (`age_s`, `first_s`, `last_s`) are seconds before the response, `null` if never.

## Control panel

`http://<host>/` shows the clock, the receiver and its survey-in, refreshed every
2 s from `/status`, and has buttons for the receiver's timing mode:

- **Start survey-in** with a minimum duration and an accuracy limit (UBX-CFG-TMODE2).
  The receiver averages its position until both are met, then switches to fixed
  mode, which steadies the PPS.
- **Fix surveyed position**: fixed mode at the survey's result. Use this before
  saving, so the next power-up starts in fixed mode instead of surveying again.
- **Timing mode off**: the receiver solves for its position every second.
- **Save receiver config** (UBX-CFG-CFG): stores the receiver's whole configuration
  in its flash, including the console UART being off.
- **Reboot tinytime.**

Actions are `POST /control` requests signed with the OTA password, the same way as
an upload (nonce from `/ota/nonce`, HMAC-SHA256 over the body), so the password never
crosses the network. The page computes the HMAC itself, since browsers don't offer
WebCrypto over plain HTTP. The receiver's ACK or NAK shows under
`gnss.last_config` on `/status`.

## PTP announce settings

ptpd's announce settings live in `sdkconfig.defaults`: domain 0, priority1 128,
clockClass 6, accuracy 1 µs, timeSource GPS. With priority1 128, ntpi (120)
stays the preferred grandmaster wherever both are visible.

## Clients

chrony:

```
server tinytime.example iburst
```

linuxptp: ptpd speaks PTP over **Layer 2** with end-to-end (E2E) delay, not UDP, on
VLAN 2. Run the client on its VLAN 2 interface (or an access port on VLAN 2):

```
[global]
network_transport L2
delay_mechanism   E2E
domainNumber      0
```

## Compared to ntpi

| ntpi | tinytime |
|---|---|
| gpsd + ts2phc steer the PHC | `gps.c` + `pps.c` |
| ptp4l grandmaster, UDPv4 | vendored ptpd, Layer 2 |
| chrony: PPS + pool fallback, NTP | `ntp_server.c`: PPS only |
| node-exporter textfile + snmpd | `/metrics` and `/status`, no SNMP |
| SSH, kanidm, A/B flashing | serial console, A/B OTA with rollback from CI |
| static IP on VLAN 1 + `eth0.2` for PTP | same: untagged + tagged VLAN 2, PTP on the VLAN only |

## Not done yet

- [ ] Check the PHC PPS test point against GPS PPS and ntpi on a scope, and
      calibrate `CONFIG_TT_PPS_EDGE_OFFSET_NS`.
- [ ] Servo tuning. The gains are linuxptp's PI defaults for a 1 s interval.
- [ ] Holdover: NTP stops answering as soon as PPS is lost, while ptpd keeps
      announcing clockClass 6. It should degrade to clockClass 7 and then 52/187,
      and NTP should keep serving with growing dispersion.
- [ ] Leap seconds. The TAI offset is a build-time constant and there is no leap
      indicator. u-blox `UBX-NAV-TIMELS` could supply both.
- [ ] Confirm the sign of the qErr correction (`PPS` steadier than `PPS_raw`).
- [ ] UDP transport for PTP, so existing ptp4l clients work unchanged.

## License

tinytime is licensed under the GNU Affero General Public License, version 3 or later
(AGPL-3.0-or-later); see [`LICENSE`](LICENSE). The vendored ptpd in `components/ptpd`
keeps its own license, Apache-2.0.
