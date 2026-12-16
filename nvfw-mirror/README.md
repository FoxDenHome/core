# nvfw-mirror

Continuously refreshing mirror of NVIDIA/Mellanox adapter-card firmware.

Scrapes the per-card "Firmware Download Center" pages under
https://network.nvidia.com/support/firmware/firmware-downloads/ and mirrors every firmware
binary it can reach, including the ARCHIVE VERSIONS tabs.

Downloads are content-verified, atomic, conditional (ETag / Last-Modified)
and strictly additive: once a build is mirrored it is never deleted, so
archive versions survive NVIDIA retiring them upstream.

## Usage

```sh
uv run nvfw-mirror --root /srv/nvidia-fw --card "ConnectX-6 Dx"
uv run nvfw-mirror --root /srv/nvidia-fw --card connectx6dx --interval 6h
uv run nvfw-mirror --list-cards
```
