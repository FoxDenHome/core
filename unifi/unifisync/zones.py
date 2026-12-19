"""Firewall zones (v2 firewall/zone). The VLANs nix manages live in the
built-in Internal zone, like the MikroTik's zone-local, so the nix rules
between them map onto Internal -> Internal policies. The WireGuard servers
(vpn.py) are in the built-in VPN zone, rules towards them are Internal -> VPN
policies."""

from typing import Any

from .api import ApiError, Console

# Built-in zones, by zone_key
INTERNAL = "internal"
EXTERNAL = "external"
VPN = "vpn"


def find(client: Console, key: str) -> dict[str, Any]:
    zones: list[dict[str, Any]] = client.v2("GET", "firewall/zone") or []
    for zone in zones:
        if zone.get("zone_key") == key:
            return zone
    raise ApiError(f"UniFi firewall zone {key} not found")
