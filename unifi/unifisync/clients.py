"""DHCP reservations (fixed IPs) from nix (flake output dhcp.json.router).

A reservation is a client record (rest/user) with use_fixedip, keyed by MAC.
nix names it, so the device shows up under its nix name in the UI.

Reservations nix doesn't declare are released (use_fixedip off, and the
local DNS record that needs it), the client record itself stays: the console
keeps those for every device it has seen.
"""

from ipaddress import ip_address, ip_interface
from typing import Any

from . import sync
from .api import Console

KIND = "reservation"


def network_for(ipv4: str, networks: list[dict[str, Any]]) -> dict[str, Any] | None:
    """The classic network (networkconf) whose subnet holds ipv4"""
    addr = ip_address(ipv4)
    for network in networks:
        subnet = network.get("ip_subnet")
        if subnet and addr in ip_interface(subnet).network:
            return network
    return None


def desired(
    leases: list[dict[str, Any]], networks: list[dict[str, Any]]
) -> tuple[dict[str, dict[str, Any]], list[str]]:
    """mac => client fields"""
    out: dict[str, dict[str, Any]] = {}
    warnings: list[str] = []
    ips: dict[str, str] = {}
    for lease in leases:
        mac = lease["mac"].lower()
        ipv4 = str(ip_interface(lease["ipv4"]).ip)
        network = network_for(ipv4, networks)
        if network is None:
            warnings.append(f"skipped {lease['name']}: {ipv4} is on no UniFi network")
            continue
        if mac in out:
            warnings.append(
                f"skipped {lease['name']}: {mac} is also {out[mac]['name']}"
            )
            continue
        if ipv4 in ips:
            warnings.append(f"skipped {lease['name']}: {ipv4} is also {ips[ipv4]}")
            continue
        ips[ipv4] = lease["name"]
        out[mac] = {
            "mac": mac,
            "name": lease["name"],
            "use_fixedip": True,
            "fixed_ip": ipv4,
            "network_id": network["_id"],
        }
    return out, warnings


def plan(client: Console, leases: list[dict[str, Any]]) -> sync.Plan:
    networks = client.classic("GET", "rest/networkconf")
    wanted, warnings = desired(leases, networks)
    live = {
        user["mac"].lower(): (user["_id"], user)
        for user in client.classic("GET", "rest/user")
        if user.get("mac")
    }
    reserved = {mac for mac, (_, user) in live.items() if user.get("use_fixedip")}
    result = sync.Plan(sync.reconcile(KIND, wanted, live, reserved), warnings)
    for change in result.changes:
        name = (change.body or {}).get("name") or ""
        change.key = f"{change.key} {name}".strip()
    return result


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    if change.action == sync.CREATE:
        client.classic("POST", "group/user", {"objects": [{"data": change.body}]})
        return
    assert change.entity_id is not None
    body = dict(change.body)
    if change.action == sync.DELETE:
        body["use_fixedip"] = False
        # The console refuses a local DNS record without a fixed IP
        # (api.err.LocalDnsRecordRequiresFixedIp). Names belong in nix (dns.py).
        body["local_dns_record_enabled"] = False
    client.classic("PUT", f"rest/user/{change.entity_id}", body)


def sort_key(change: sync.Change) -> int:
    """Releases first, then updates, then creates, so moved IPs are free"""
    return {sync.DELETE: 0, sync.UPDATE: 1, sync.CREATE: 2}[change.action]
