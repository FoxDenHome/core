"""A small routers.json in the shape nix/modules/lib/routers.nix makes"""

from typing import Any


def vlan(
    name: str,
    vlan_id: int,
    ipv6: bool = True,
    vip: bool = True,
    ipv4: bool = True,
) -> dict[str, Any]:
    n = vlan_id
    out: dict[str, Any] = {
        "name": name,
        "vlanId": vlan_id,
        "native": vlan_id == 1,
        "leaseTime": "1h",
        "interfaceList": f"iface-{name}",
        "mtu": 9000,
        "vips": [],
        "ipv4": None,
        "ipv6": None,
        "routers": {
            "router": {"ipv4": None, "ipv6": None, "pool": None},
            "router-backup": {"ipv4": None, "ipv6": None, "pool": None},
        },
    }
    if not ipv4:
        return out
    out["ipv4"] = {
        "network": f"10.{n}.0.0/16",
        "gateway": f"10.{n}.0.1",
        "dns": [f"10.{n}.0.1", f"10.{n}.1.1", f"10.{n}.1.2"],
        "ntp": [f"10.{n}.1.1", f"10.{n}.1.2"],
        "domain": "foxden.network",
    }
    out["routers"]["router"].update(
        ipv4=f"10.{n}.1.1/16", pool=f"10.{n}.100.0-10.{n}.149.255"
    )
    out["routers"]["router-backup"].update(
        ipv4=f"10.{n}.1.2/16", pool=f"10.{n}.150.0-10.{n}.199.255"
    )
    if vip:
        out["vips"] = [{"name": "gateway", "ipv4": f"10.{n}.0.1", "vrid": 1}]
    if ipv6:
        prefix = f"fd2c:f4cb:63be:{n:x}"
        out["ipv6"] = {
            "network": f"{prefix}::/64",
            "dns": [f"{prefix}::1", f"{prefix}::101", f"{prefix}::102"],
            "ntp": [f"{prefix}::101", f"{prefix}::102"],
        }
        out["routers"]["router"]["ipv6"] = f"{prefix}::101/64"
        out["routers"]["router-backup"]["ipv6"] = f"{prefix}::102/64"
        if vip:
            out["vips"][0].update(ipv6=f"{prefix}::1", vrid6=2)
    return out


def plan() -> dict[str, Any]:
    return {
        "routers": {
            "router": {
                "addresses": [
                    {"address": "10.100.0.1/16", "interface": "wg-vpn", "local": True},
                    {
                        "address": "fd2c:f4cb:63be::a64:1/112",
                        "interface": "wg-vpn",
                        "local": True,
                    },
                    {"address": "10.99.1.1/16", "interface": "wg-s2s", "local": True},
                    {
                        "address": "fd2c:f4cb:63be::a63:101/112",
                        "interface": "wg-s2s",
                        "local": True,
                    },
                    {"address": "10.99.0.1/32", "interface": "wg-s2s", "local": True},
                    {
                        "address": "100.65.0.41/32",
                        "interface": "wg-cghmn",
                        "local": False,
                    },
                ]
            },
            "router-backup": {"addresses": []},
        },
        "vlans": [
            vlan("mgmt", 1),
            vlan("lan", 2),
            vlan("retro", 7, ipv6=False),
            vlan("wolnet", 666, ipv4=False, ipv6=False),
        ],
    }
