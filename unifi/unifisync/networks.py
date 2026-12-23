"""Networks (VLANs, DHCP scopes, network boot, IPv6) from the addressing plan (flake output
routers.json, nix/modules/lib/routers.nix).

The plan describes the two VRRP MikroTik routers. The UniFi gateway takes over
each VLAN's gateway VIP (10.<vlan>.0.1, fd2c:f4cb:63be:<vlan>::1). The routers'
own addresses (10.<vlan>.1.1 and .2, ...) don't exist on it, so DNS and NTP
servers the plan points at them are handed out as the gateway instead, and the
two routers' DHCP pools merge into one range.
"""

from ipaddress import ip_address, ip_interface, ip_network
from typing import Any

from . import sync, zones
from .api import Console

KIND = "network"
RESOURCE = "rest/networkconf"
DURATION_UNITS = {"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800}


def parse_duration(value: str) -> int:
    """RouterOS-style 1d, 1h30m, ... in seconds"""
    total = 0
    number = ""
    for char in value:
        if char.isdigit():
            number += char
        elif char in DURATION_UNITS and number:
            total += int(number) * DURATION_UNITS[char]
            number = ""
        else:
            raise ValueError(f"Bad duration {value!r}")
    if number:
        total += int(number)
    return total


def router_addresses(plan: dict[str, Any]) -> set[str]:
    """Every address the plan gives the routers themselves (not the VIPs)"""
    out: set[str] = set()
    for vlan in plan["vlans"]:
        for mine in vlan["routers"].values():
            for family in ("ipv4", "ipv6"):
                if mine.get(family):
                    out.add(str(ip_interface(mine[family]).ip))
    for router in plan["routers"].values():
        for extra in router["addresses"]:
            out.add(str(ip_interface(extra["address"]).ip))
    return out


def gateway(vlan: dict[str, Any], family: str) -> str | None:
    """The address the UniFi gateway takes on vlan: its VIP, or the primary
    router's own address on VLANs without one"""
    for vip in vlan["vips"]:
        if vip.get(family):
            address: str = vip[family]
            return address
    for name in sorted(vlan["routers"]):
        own = vlan["routers"][name].get(family)
        if own:
            return str(ip_interface(own).ip)
    return None


def _servers(addresses: list[str] | None, gw: str, routers: set[str]) -> list[str]:
    """addresses, with the routers' own replaced by the gateway, deduplicated"""
    out: list[str] = []
    for address in addresses or []:
        address = gw if address in routers else address
        if address not in out:
            out.append(address)
    return out


def _pool_range(vlan: dict[str, Any]) -> dict[str, str] | None:
    starts = []
    stops = []
    for mine in vlan["routers"].values():
        if mine.get("pool"):
            start, stop = mine["pool"].split("-")
            starts.append(ip_address(start))
            stops.append(ip_address(stop))
    if not starts:
        return None
    return {"start": str(min(starts)), "stop": str(max(stops))}


DNS_SLOTS = 4
NTP_SLOTS = 2
# Network purposes that are LANs, not WAN or VPN (vpn.py has the tunnels)
LAN_PURPOSES = ("corporate", "guest", "vlan-only")


def _slots(prefix: str, values: list[str], count: int) -> dict[str, str]:
    """prefix_1 .. prefix_<count>, unused ones emptied"""
    padded = values[:count] + [""] * (count - len(values[:count]))
    return {f"{prefix}_{i + 1}": v for i, v in enumerate(padded)}


def desired_network(
    vlan: dict[str, Any], routers: set[str], zone_id: str
) -> dict[str, Any]:
    vlan_id = vlan["vlanId"]
    base: dict[str, Any] = {
        "name": vlan["name"],
        "enabled": True,
        "vlan_enabled": vlan_id != 1,
    }
    if vlan_id != 1:
        base["vlan"] = vlan_id
    ipv4 = vlan["ipv4"]
    if ipv4 is None:
        # Layer 2 only, the gateway has no address on it
        return {**base, "purpose": "vlan-only"}

    gw4 = gateway(vlan, "ipv4")
    assert gw4 is not None, f"VLAN {vlan['name']} has no gateway address"
    network4 = ip_network(ipv4["network"])
    body: dict[str, Any] = {
        **base,
        "purpose": "corporate",
        "networkgroup": "LAN",
        "firewall_zone_id": zone_id,
        "ip_subnet": f"{gw4}/{network4.prefixlen}",
        "auto_scale_enabled": False,
        "setting_preference": "manual",
        "internet_access_enabled": True,
        "network_isolation_enabled": False,
        "lte_lan_enabled": False,
    }
    pool = _pool_range(vlan)
    if pool is None:
        body["dhcpd_enabled"] = False
    else:
        ntp = _servers(ipv4.get("ntp"), gw4, routers)
        netboot = vlan.get("netboot")
        body.update(
            {
                "dhcpd_enabled": True,
                "dhcpd_start": pool["start"],
                "dhcpd_stop": pool["stop"],
                "dhcpd_leasetime": parse_duration(vlan["leaseTime"] or "1d"),
                "dhcpd_conflict_checking": True,
                "dhcpd_gateway_enabled": False,
                "dhcpd_dns_enabled": True,
                **_slots("dhcpd_dns", _servers(ipv4["dns"], gw4, routers), DNS_SLOTS),
                "dhcpd_ntp_enabled": bool(ntp),
                **_slots("dhcpd_ntp", ntp, NTP_SLOTS),
                "domain_name": ipv4.get("domain") or "",
                "dhcpd_boot_enabled": netboot is not None,
            }
        )
        if netboot is not None:
            body["dhcpd_boot_server"] = netboot["server"]
            body["dhcpd_boot_filename"] = netboot["filename"]

    ipv6 = vlan["ipv6"]
    gw6 = gateway(vlan, "ipv6")
    if ipv6 is not None and gw6 is not None:
        # SLAAC with the ULA prefix every host in nix is addressed from
        body.update(
            {
                "ipv6_interface_type": "static",
                "ipv6_subnet": f"{gw6}/{ip_network(ipv6['network']).prefixlen}",
                "ipv6_client_address_assignment": "slaac",
                "ipv6_ra_enabled": True,
                "ipv6_ra_priority": "high",
                "dhcpdv6_dns_auto": False,
                **_slots("dhcpdv6_dns", _servers(ipv6["dns"], gw6, routers), DNS_SLOTS),
            }
        )
    return body


def desired(plan: dict[str, Any], zone_id: str) -> dict[str, dict[str, Any]]:
    """VLAN id (as str) => networkconf body"""
    routers = router_addresses(plan)
    return {
        str(vlan["vlanId"]): desired_network(vlan, routers, zone_id)
        for vlan in plan["vlans"]
    }


def vlan_key(network: dict[str, Any]) -> str:
    """The VLAN id a LAN is on, as str: the untagged one is VLAN 1"""
    return str(network.get("vlan")) if network.get("vlan_enabled") else "1"


def fetch_live(client: Console) -> dict[str, tuple[str, dict[str, Any]]]:
    return {
        vlan_key(n): (n["_id"], n)
        for n in client.classic("GET", RESOURCE)
        if n.get("purpose") in LAN_PURPOSES
    }


def plan(client: Console, routers_plan: dict[str, Any]) -> sync.Plan:
    zone_id = zones.find(client, zones.INTERNAL)["_id"]
    wanted = desired(routers_plan, zone_id)
    live = fetch_live(client)
    prunable = {
        key
        for key, (_, body) in live.items()
        if key != "1" and not body.get("attr_no_delete")
    }
    result = sync.Plan(sync.reconcile(KIND, wanted, live, prunable))
    for change in result.changes:
        change.key = f"vlan {change.key} ({(change.body or {}).get('name')})"
    return result


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    if change.action == sync.CREATE:
        client.classic("POST", RESOURCE, change.body)
    elif change.action == sync.UPDATE:
        assert change.entity_id is not None
        client.classic("PUT", f"{RESOURCE}/{change.entity_id}", change.body)
    else:
        assert change.entity_id is not None
        client.classic("DELETE", f"{RESOURCE}/{change.entity_id}")
