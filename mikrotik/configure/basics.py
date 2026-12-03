from collections.abc import Callable
from dataclasses import dataclass, field
from ipaddress import IPv6Address, ip_interface, ip_network
from json import loads as json_loads
from subprocess import check_output
from typing import Any

from configure.firewall import _sync_firewall_table
from configure.foxmail import CONTAINER as FOXMAIL_CONTAINER
from configure.util import (
    CONTAINER_HOST,
    ROUTERS,
    MTikFirewallRule,
    MTikRouter,
    format_mtik_bool,
    format_weird_mtik_ip,
    load_blocked_networks,
    load_plan,
    mtik_path,
    parse_mtik_bool,
)

# Everything a router needs besides users, passwords, WireGuard keys/peers
# and certificates, so a reset router can be brought back with configure.py.
# The addressing plan (VLANs, VIPs, router addresses) comes from nix.

SECRETS_PATH = mtik_path("secrets/dashboard.yaml")

TRUE = format_mtik_bool(True)
FALSE = format_mtik_bool(False)

ULA_RANGE = "fd2c:f4cb:63be::/60"
TIME_ZONE = "America/Los_Angeles"
WAN_ONLINE_SCRIPT = "/system/script/run wan-online-adjust\r\n"

NTP_POOL = [{"address": f"{i}.pool.ntp.org"} for i in range(4)]
# Valueless flag, the API doesn't read it back as "true"
ROUTE_CREATE_ONLY = frozenset({"blackhole"})


@dataclass(frozen=True, kw_only=True)
class MTikTable:
    path: str
    # Attributes identifying a row, only sent when adding it
    key: tuple[str, ...]
    rows: list[dict[str, str]]
    # Only sent when adding, as scripts change them at runtime or they read back differently
    create_only: frozenset[str] = frozenset()
    # Which unlisted rows get removed, None leaves them all alone
    prune: Callable[[dict[str, str]], bool] | None = None
    # Ports and default entries always exist, those can only be updated
    can_add: bool = True


@dataclass(frozen=True, kw_only=True)
class MTikSettings:
    path: str
    attribs: dict[str, str]


@dataclass(kw_only=True)
class MTikBasics:
    config: list[MTikTable | MTikSettings] = field(default_factory=list)
    # Keyed by /ip(v6)/firewall/<table>
    firewall: dict[str, list[MTikFirewallRule]] = field(default_factory=dict)

    def table(
        self, path: str, key: tuple[str, ...], rows: list[dict[str, str]], **kwargs: Any
    ) -> None:
        self.config.append(MTikTable(path=path, key=key, rows=rows, **kwargs))

    def settings(self, path: str, **attribs: str) -> None:
        self.config.append(MTikSettings(path=path, attribs=attribs))


def _prune_all(_: dict[str, str]) -> bool:
    return True


def _not_veth(row: dict[str, str]) -> bool:
    # containers.py owns everything on the container veths
    return not row.get("interface", "").startswith("veth-")


def _in_lists(*lists: str) -> Callable[[dict[str, str]], bool]:
    return lambda row: row.get("list") in lists


def _is_system_row(row: dict[str, str]) -> bool:
    return any(
        parse_mtik_bool(row.get(flag, FALSE))
        for flag in ("dynamic", "builtin", "default")
    )


def _same(current: str, wanted: str) -> bool:
    # RouterOS may reorder list values
    return current == wanted or sorted(current.split(",")) == sorted(wanted.split(","))


def _ip(address: str) -> str:
    return str(ip_interface(address).ip)


def _host(address: str) -> str:
    return format_weird_mtik_ip(_ip(address))


def _is_ipv4(address: str) -> bool:
    return ip_interface(address).version == 4


def _dhcp6_dns_value(servers: list[str]) -> str:
    # Option 23, the addresses back to back
    return "0x" + "".join(IPv6Address(server).packed.hex() for server in servers)


def _dhcp6_ntp_value(servers: list[str]) -> str:
    # Option 56, an NTP_SUBOPTION_SRV_ADDR (1, 16 bytes) per server
    return "0x" + "".join(
        "00010010" + IPv6Address(server).packed.hex() for server in servers
    )


def _sync_table(
    api: Any, table: MTikTable, matched: set[str], seen: dict[str, set[str]]
) -> None:
    resource = api.get_resource(table.path)
    rows = resource.get()
    # Only the rows from before syncing, not those added by an earlier table of the path
    seen.setdefault(table.path, {row["id"] for row in rows})
    deployed = [
        row
        for row in rows
        if not parse_mtik_bool(row.get("dynamic", FALSE)) and row["id"] not in matched
    ]
    for wanted in table.rows:
        match = next(
            (
                row
                for row in deployed
                if all(_same(row.get(k, ""), wanted[k]) for k in table.key)
            ),
            None,
        )
        if match is None:
            if not table.can_add:
                print(
                    f"### WARNING: No {table.path} entry",
                    {k: wanted[k] for k in table.key},
                )
                continue
            print(f"### Adding {table.path} entry", wanted)
            resource.add(**wanted)
            continue
        deployed.remove(match)
        matched.add(match["id"])
        changes = {
            k: v
            for k, v in wanted.items()
            if k not in table.key
            and k not in table.create_only
            # Flags like ntp-none only read back when set
            and not _same(match.get(k, FALSE if v == FALSE else ""), v)
        }
        if changes:
            print(
                f"### Updating {table.path} entry",
                {k: wanted[k] for k in table.key},
                {k: (match.get(k, ""), v) for k, v in changes.items()},
            )
            resource.set(id=match["id"], **changes)


def _prune_table(api: Any, table: MTikTable, matched: set[str], seen: set[str]) -> None:
    if table.prune is None:
        return
    resource = api.get_resource(table.path)
    for row in resource.get():
        # Rows not seen before syncing were just added
        if row["id"] in matched or row["id"] not in seen:
            continue
        if _is_system_row(row) or not table.prune(row):
            continue
        print(f"### Removing stray {table.path} entry", row)
        resource.remove(id=row["id"])


def _sync_settings(api: Any, settings: MTikSettings) -> None:
    resource = api.get_resource(settings.path)
    current = resource.get()[0]
    changes = {
        k: v for k, v in settings.attribs.items() if not _same(current.get(k, ""), v)
    }
    if changes:
        print(f"### Updating {settings.path}", changes)
        resource.set(**changes)


def refresh_basics_router(basics: MTikBasics, router: MTikRouter) -> None:
    print(f"## {router.host}")
    api = router.connection().get_api()

    # Paths can be split over several tables, rows matched by any of them stay
    matched: dict[str, set[str]] = {}
    seen: dict[str, set[str]] = {}
    for item in basics.config:
        if isinstance(item, MTikSettings):
            _sync_settings(api, item)
        else:
            _sync_table(api, item, matched.setdefault(item.path, set()), seen)
    # Backwards, so references (list members, addresses, ...) go before what they reference
    for item in reversed(basics.config):
        if isinstance(item, MTikTable):
            _prune_table(api, item, matched[item.path], seen[item.path])

    for path, rules in basics.firewall.items():
        resource = api.get_resource(path)
        _sync_firewall_table(resource, resource.get(dynamic=FALSE), rules)


def _ethernet(default_name: str, name: str, **attribs: str) -> dict[str, str]:
    return {"default-name": default_name, "name": name, **attribs}


# The port carrying all VLANs (native one untagged) into the bridge
TRUNK = "trunk"
BRIDGE = "bridge"

# Physical ports per board, renamed so the rest of the config is board independent
FLOW_CONTROL = {"rx-flow-control": "on", "tx-flow-control": "on"}
ETHERNET: dict[str, list[dict[str, str]]] = {
    # CCR2004-1G-12S+2XS
    "router": [
        _ethernet("ether1", "oob", comment="eth1", l2mtu="1514", **FLOW_CONTROL),
        _ethernet(
            "sfp28-1",
            TRUNK,
            mtu="9000",
            l2mtu="9092",
            **{"auto-negotiation": FALSE, "fec-mode": "fec91"},
            **FLOW_CONTROL,
        ),
        _ethernet(
            "sfp28-2",
            "sfpx2",
            disabled=TRUE,
            **{"auto-negotiation": FALSE, "fec-mode": "fec74"},
            **FLOW_CONTROL,
        ),
        *(
            _ethernet(f"sfp-sfpplus{i}", f"sfp{i}", disabled=TRUE, **FLOW_CONTROL)
            for i in range(1, 12)
        ),
        _ethernet("sfp-sfpplus12", "wan", comment="sfp1", **FLOW_CONTROL),
    ],
    # RB5009UG+S+
    "router-backup": [
        _ethernet(
            "ether1",
            "wan",
            comment="eth1",
            advertise="1G-baseT-full,2.5G-baseT",
            l2mtu="1514",
            **FLOW_CONTROL,
        ),
        *(
            _ethernet(
                f"ether{i}", f"eth{i}", disabled=TRUE, l2mtu="1514", **FLOW_CONTROL
            )
            for i in range(2, 8)
        ),
        _ethernet("ether8", "oob", comment="eth8", l2mtu="1514", **FLOW_CONTROL),
        _ethernet(
            "sfp-sfpplus1",
            TRUNK,
            comment="sfp1",
            mtu="9000",
            l2mtu="9092",
            **FLOW_CONTROL,
        ),
    ],
}

# The out-of-band port, for a laptop plugged in when everything else is broken
OOB_NETWORK = "192.168.88.0/24"
OOB_POOL = "192.168.88.100-192.168.88.200"
OOB_ADDRESS = {"router": "192.168.88.1/24", "router-backup": "192.168.88.100/24"}
TMPFS_SIZE = {"router": "256000000", "router-backup": "128000000"}


def _wireguard(name: str, port: int) -> dict[str, str]:
    # Keys and peers are set by hand (and by the VPN portal for wg-vpn)
    return {"name": name, "listen-port": str(port), "mtu": "1280"}


def _add_common(basics: MTikBasics, name: str) -> None:
    basics.table(
        "/interface/ethernet", ("default-name",), ETHERNET[name], can_add=False
    )
    basics.table(
        "/disk",
        ("slot",),
        [
            {
                "slot": "tmpfs-scratch",
                "type": "tmpfs",
                "tmpfs-max-size": TMPFS_SIZE[name],
            }
        ],
        create_only=frozenset({"type", "tmpfs-max-size"}),
    )
    basics.settings("/system/identity", name=name)
    basics.settings(
        "/system/clock", **{"time-zone-autodetect": FALSE, "time-zone-name": TIME_ZONE}
    )
    basics.settings("/system/ntp/client", enabled=TRUE)
    basics.settings("/ip/firewall/connection/tracking", **{"loose-tcp-tracking": FALSE})
    basics.table(
        "/ip/service",
        ("name",),
        [
            {"name": "ftp", "disabled": TRUE},
            {"name": "telnet", "disabled": TRUE},
            {"name": "winbox", "available-from": "10.0.0.0/8"},
            {"name": "api-ssl", "disabled": TRUE},
        ],
        can_add=False,
    )


def _add_bridge(basics: MTikBasics, vlans: list[dict[str, Any]]) -> None:
    # A VLAN-filtering bridge with the trunk as its only port, so tunnels
    # (L2TP, EoIP, ...) and veths can later join VLANs as further ports.
    # Every VLAN, the native one included, is a VLAN interface on the bridge;
    # the bridge itself carries nothing untagged.
    native = next(vlan for vlan in vlans if vlan["native"])
    basics.table(
        "/interface/bridge",
        ("name",),
        [
            {
                "name": BRIDGE,
                "vlan-filtering": TRUE,
                "frame-types": "admit-only-vlan-tagged",
                "ingress-filtering": TRUE,
                # An unused VLAN, so untagged frames from the router never land
                # in mgmt should frame-types ever be relaxed
                "pvid": "4094",
                # Single port, and BPDUs have no business reaching the switch
                "protocol-mode": "none",
                "igmp-snooping": FALSE,
                # Takes the MAC of the first added port, the trunk
                "auto-mac": TRUE,
                "mtu": "9000",
            }
        ],
        prune=_prune_all,
    )
    basics.table(
        "/interface/bridge/port",
        ("bridge", "interface"),
        [
            {
                "bridge": BRIDGE,
                "interface": TRUNK,
                "pvid": str(native["vlanId"]),
                "frame-types": "admit-all",
                "ingress-filtering": TRUE,
            }
        ],
        prune=_prune_all,
    )
    basics.table(
        "/interface/bridge/vlan",
        ("bridge", "vlan-ids"),
        [
            {
                "bridge": BRIDGE,
                "vlan-ids": str(vlan["vlanId"]),
                "tagged": BRIDGE if vlan["native"] else f"{BRIDGE},{TRUNK}",
                "untagged": TRUNK if vlan["native"] else "",
            }
            for vlan in vlans
        ],
        prune=_prune_all,
    )


def make_internal_basics(
    plan: dict[str, Any],
    router: MTikRouter,
    snmp_community: str,
    blocked: dict[str, list[str]] | None = None,
) -> MTikBasics:
    name = router.name
    cfg = plan["routers"][name]
    index = cfg["index"]
    primary = index == 1
    vlans = plan["vlans"]
    basics = MTikBasics()
    _add_common(basics, name)

    native = next(vlan for vlan in vlans if vlan["native"])

    if name == "router":
        basics.table(
            "/interface/ethernet/switch",
            ("name",),
            [{"name": "switch1", "cpu-flow-control": TRUE}],
            can_add=False,
        )

    # Interfaces
    _add_bridge(basics, vlans)
    basics.table(
        "/interface/vlan",
        ("name",),
        [
            {
                "name": f"vlan-{vlan['name']}",
                "interface": BRIDGE,
                "vlan-id": str(vlan["vlanId"]),
                "mtu": str(vlan["mtu"]),
            }
            for vlan in vlans
        ],
        prune=_prune_all,
    )
    basics.table(
        "/interface/wireguard",
        ("name",),
        [
            _wireguard("wg-vpn", 13231),
            _wireguard("wg-s2s", 13232),
            _wireguard("wg-cghmn", 22351),
        ],
    )
    # No public IPv6 (it came over 6to4 from redfox), until the ISP has it natively
    basics.table("/interface/6to4", ("name",), [], prune=_prune_all)

    # VRRP, the native VLAN's instances are the group authority for the others
    vrrp: list[dict[str, str]] = []
    vrrp_lists: list[tuple[str, str]] = []
    for vlan in sorted(vlans, key=lambda vlan: not vlan["native"]):
        iface = f"vlan-{vlan['name']}"
        for vip in vlan["vips"]:
            for suffix, vrid, family in (("", "vrid", "ipv4"), ("6", "vrid6", "ipv6")):
                if vrid not in vip:
                    continue
                vrrp_name = f"vrrp-{vlan['name']}-{vip['name']}{suffix}"
                authority = (
                    "self"
                    if vlan["native"]
                    else f"vrrp-{native['name']}-{vip['name']}{suffix}"
                )
                row = {
                    "name": vrrp_name,
                    "interface": iface,
                    "vrid": str(vip[vrid]),
                    "group-authority": authority,
                    # wan-online-adjust moves it between online and offline
                    "priority": str(router.vrrp_priority_online),
                }
                if family == "ipv4":
                    row["version"] = "2"
                else:
                    row["v3-protocol"] = "ipv6"
                vrrp.append(row)
                vrrp_lists.append((vrrp_name, vlan["interfaceList"]))
    basics.table(
        "/interface/vrrp",
        ("name",),
        vrrp,
        create_only=frozenset({"priority"}),
        prune=_prune_all,
    )

    # Interface lists
    vlan_lists = sorted(
        {
            vlan["interfaceList"]
            for vlan in vlans
            if vlan["interfaceList"] not in (None, "zone-local")
        }
    )
    basics.table(
        "/interface/list",
        ("name",),
        [{"name": list_name} for list_name in vlan_lists]
        + [
            {"name": "zone-wan"},
            {"name": "zone-vpn"},
            {"name": "no-internet"},
            {"name": "zone-local", "include": ",".join(vlan_lists)},
        ],
        prune=_prune_all,
    )
    members = [
        (f"vlan-{vlan['name']}", vlan["interfaceList"])
        for vlan in vlans
        if vlan["interfaceList"] is not None
    ]
    members += vrrp_lists
    members += [
        ("wan", "zone-wan"),
        ("wg-cghmn", "iface-cghmn"),
        ("wg-cghmn", "no-internet"),
        ("wg-cghmn", "zone-vpn"),
        ("wg-s2s", "zone-local"),
        ("wg-s2s", "zone-vpn"),
        ("wg-vpn", "zone-local"),
        ("wg-vpn", "zone-vpn"),
    ]
    basics.table(
        "/interface/list/member",
        ("interface", "list"),
        [{"interface": iface, "list": list_name} for iface, list_name in members],
        prune=_not_veth,
    )

    # Pools
    pools = []
    for vlan in vlans:
        mine = vlan["routers"][name]
        if mine["pool"] is not None:
            pools.append({"name": f"pool-{vlan['name']}", "ranges": mine["pool"]})
    pools.append({"name": "pool-oob", "ranges": OOB_POOL})
    basics.table("/ip/pool", ("name",), pools, prune=_prune_all)
    basics.table("/ipv6/pool", ("name",), [], prune=_prune_all)

    # Addresses
    addresses: list[dict[str, str]] = []
    addresses6: list[dict[str, str]] = []
    local_ips: list[str] = []
    for vlan in vlans:
        mine = vlan["routers"][name]
        iface = f"vlan-{vlan['name']}"
        if mine["ipv4"] is not None:
            addresses.append({"address": mine["ipv4"], "interface": iface})
            local_ips.append(_host(mine["ipv4"]))
        if mine["ipv6"] is not None:
            addresses6.append(
                {"address": mine["ipv6"], "interface": iface, "advertise": TRUE}
            )
            local_ips.append(_host(mine["ipv6"]))
        for vip in vlan["vips"]:
            addresses.append(
                {
                    "address": f"{vip['ipv4']}/32",
                    "interface": f"vrrp-{vlan['name']}-{vip['name']}",
                }
            )
            local_ips.append(vip["ipv4"])
            if "ipv6" in vip:
                addresses6.append(
                    {
                        "address": f"{vip['ipv6']}/128",
                        "interface": f"vrrp-{vlan['name']}-{vip['name']}6",
                        "advertise": FALSE,
                    }
                )
                local_ips.append(_host(vip["ipv6"]))
    for extra in cfg["addresses"]:
        if _is_ipv4(extra["address"]):
            addresses.append(
                {"address": extra["address"], "interface": extra["interface"]}
            )
        else:
            addresses6.append(
                {
                    "address": extra["address"],
                    "interface": extra["interface"],
                    "advertise": FALSE,
                }
            )
        if extra["local"]:
            local_ips.append(_host(extra["address"]))
    addresses.append({"address": OOB_ADDRESS[name], "interface": "oob"})
    basics.table("/ip/address", ("address", "interface"), addresses, prune=_not_veth)
    basics.table("/ipv6/address", ("address", "interface"), addresses6, prune=_not_veth)

    # DHCP and router advertisements
    servers = []
    networks = []
    nds = []
    servers6 = []
    options6 = []
    for vlan in vlans:
        mine = vlan["routers"][name]
        iface = f"vlan-{vlan['name']}"
        ipv4 = vlan["ipv4"]
        if ipv4 is None:
            continue
        server = {
            "name": f"dhcp-{vlan['name']}",
            "interface": iface,
            "address-pool": f"pool-{vlan['name']}"
            if mine["pool"] is not None
            else "static-only",
            "lease-time": vlan["leaseTime"],
            "allow-dual-stack-queue": FALSE,
        }
        if not primary:
            # Leave the primary time to answer first
            server["authoritative"] = "after-10sec-delay"
        servers.append(server)
        network = ip_network(ipv4["network"])
        networks.append(
            {
                "address": str(network),
                "gateway": ipv4["gateway"],
                "dns-server": ",".join(ipv4["dns"]),
                "netmask": str(network.prefixlen),
                "domain": ipv4["domain"] or "",
                # Has to be cleared for ntp-server to take
                "ntp-none": format_mtik_bool(ipv4["ntp"] is None),
                "ntp-server": ",".join(ipv4["ntp"] or []),
            }
        )
        ipv6 = vlan["ipv6"]
        if ipv6 is not None:
            # SLAAC for addresses, stateless DHCPv6 (O flag) for the rest
            nds.append(
                {
                    "interface": iface,
                    "advertise-dns": "yes",
                    "dns": ",".join(ipv6["dns"]),
                    "ra-interval": "1m-3m",
                    "ra-preference": "high" if primary else "medium",
                    "managed-address-configuration": FALSE,
                    "other-configuration": TRUE,
                }
            )
            options6 += [
                {
                    "name": f"dns-{vlan['name']}",
                    "code": "23",
                    "value": _dhcp6_dns_value(ipv6["dns"]),
                },
                {
                    "name": f"ntp-{vlan['name']}",
                    "code": "56",
                    "value": _dhcp6_ntp_value(ipv6["ntp"]),
                },
            ]
            # Only answers information requests, no address or prefix pools
            servers6.append(
                {
                    "name": f"dhcp-{vlan['name']}",
                    "interface": iface,
                    "address-pool": "static-only",
                    "prefix-pool": "static-only",
                    "dhcp-option": f"dns-{vlan['name']},ntp-{vlan['name']}",
                }
            )
    servers.append(
        {
            "name": "dhcp-oob",
            "interface": "oob",
            "address-pool": "pool-oob",
            "lease-time": "1h",
            "allow-dual-stack-queue": FALSE,
            "bootp-support": "none",
        }
    )
    networks.append(
        {
            "address": OOB_NETWORK,
            "dns-none": TRUE,
            "ntp-none": TRUE,
            "gateway": "",
            "boot-file-name": "",
        }
    )
    basics.table("/ip/dhcp-server", ("name",), servers, prune=_prune_all)
    basics.table("/ip/dhcp-server/network", ("address",), networks)
    basics.settings("/ip/dhcp-server/config", **{"store-leases-disk": "never"})
    basics.table("/ipv6/dhcp-server/option", ("name",), options6, prune=_prune_all)
    basics.table("/ipv6/dhcp-server/option/sets", ("name",), [], prune=_prune_all)
    basics.table("/ipv6/dhcp-server", ("name",), servers6, prune=_prune_all)
    basics.table("/ipv6/nd", ("interface",), nds, prune=_prune_all)
    basics.table(
        "/ipv6/nd", ("default",), [{"default": TRUE, "disabled": TRUE}], can_add=False
    )

    # Uplinks
    basics.table(
        "/ip/dhcp-client",
        ("interface",),
        [
            {
                "interface": "wan",
                "default-route-distance": "5",
                "use-peer-ntp": FALSE,
                "script": WAN_ONLINE_SCRIPT,
            }
        ],
    )
    basics.table("/ipv6/dhcp-client", ("interface",), [], prune=_prune_all)
    basics.table(
        "/tool/netwatch",
        ("comment",),
        [
            {
                "comment": "monitor-default",
                "type": "icmp",
                "host": "8.8.8.8",
                "interval": "30s",
                "timeout": "1s",
                "startup-delay": "1m",
                "up-script": WAN_ONLINE_SCRIPT,
                "down-script": WAN_ONLINE_SCRIPT,
            }
        ],
    )

    # Address lists, before the routing config referencing them
    # firewall.py drops new connections from the blocked lists
    blocked_rows = [
        {"list": list_name, "address": format_weird_mtik_ip(net)}
        for list_name, nets in (blocked or {}).items()
        for net in nets
    ]
    blocked_names = tuple((blocked or {}).keys())
    basics.table(
        "/ip/firewall/address-list",
        ("list", "address"),
        [{"list": "local-ip", "address": ip} for ip in local_ips if "." in ip]
        + [row for row in blocked_rows if "." in row["address"]],
        prune=_in_lists("local-ip", *blocked_names),
    )
    basics.table(
        "/ipv6/firewall/address-list",
        ("list", "address"),
        [{"list": "local-ip", "address": ip} for ip in local_ips if "." not in ip]
        + [row for row in blocked_rows if "." not in row["address"]],
        prune=_in_lists("local-ip", "bgp6-redfox", "ipv6-dhcp-ranges", *blocked_names),
    )

    # Routing
    routes = [
        {"dst-address": net, "blackhole": TRUE}
        for net in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")
    ]
    # Over the other router while the WAN is down
    routes.append(
        {
            "dst-address": "0.0.0.0/0",
            "gateway": native["ipv4"]["gateway"],
            "distance": "10",
        }
    )
    if primary:
        routes.append({"dst-address": "100.64.0.0/10", "gateway": "wg-cghmn"})
    basics.table(
        "/ip/route",
        ("dst-address",),
        routes,
        create_only=ROUTE_CREATE_ONLY,
        prune=_prune_all,
    )
    basics.table(
        "/ipv6/route",
        ("dst-address",),
        [{"dst-address": ULA_RANGE, "blackhole": TRUE}],
        create_only=ROUTE_CREATE_ONLY,
        prune=_prune_all,
    )
    # Leftovers of the iBGP session announcing our public IPv6 to redfox.
    # Connections go before the instance and the filters they use.
    basics.table("/routing/filter/rule", ("chain", "rule"), [], prune=_prune_all)
    basics.table("/routing/bgp/instance", ("name",), [], prune=_prune_all)
    basics.table("/routing/bgp/connection", ("name",), [], prune=_prune_all)

    # Services
    basics.settings("/ip/settings", **{"rp-filter": "loose", "tcp-syncookies": TRUE})
    basics.settings(
        "/ipv6/settings",
        **{
            "accept-redirects": "no",
            "accept-router-advertisements": "yes",
            "accept-router-advertisements-on": "zone-wan",
        },
    )
    basics.settings(
        "/ip/neighbor/discovery-settings",
        **{"lldp-mac-phy-config": TRUE, "lldp-vlan-info": TRUE},
    )
    basics.settings("/ip/cloud", **{"update-time": FALSE})
    basics.settings(
        "/ip/dns",
        **{
            "allow-remote-requests": TRUE,
            "cache-max-ttl": "1d",
            "cache-size": "65536",
            "verify-doh-cert": TRUE,
        },
    )
    basics.table(
        "/ip/dns/forwarders",
        ("name",),
        [
            {"name": "getflix", "dns-servers": "54.187.61.200,169.55.51.86"},
            {"name": "cghmn", "dns-servers": "100.64.12.1"},
        ],
    )
    basics.settings(
        "/ip/ssh",
        **{
            "forwarding-enabled": "local",
            "known-hosts-validation": FALSE,
            "strong-crypto": TRUE,
        },
    )
    basics.table(
        "/ip/service",
        ("name",),
        [{"name": "www-ssl", "tls-version": "only-1.2"}],
        can_add=False,
    )
    basics.settings("/system/ntp/server", enabled=TRUE)
    basics.table(
        "/system/ntp/client/servers",
        ("address",),
        # ntpi
        [{"address": "10.2.1.123"}] + NTP_POOL,
        prune=_prune_all,
    )
    basics.settings("/system/routerboard/settings", **{"auto-upgrade": TRUE})
    # Leftovers of RADIUS logins, an SMB share for IPMI, IPFIX export, a CAKE
    # queue and DHCP options. Option sets go before their options.
    basics.table("/queue/type", ("name",), [], prune=_prune_all)
    basics.table("/queue/simple", ("name",), [], prune=_prune_all)
    basics.table("/ip/dhcp-server/option", ("name",), [], prune=_prune_all)
    basics.table("/ip/dhcp-server/option/sets", ("name",), [], prune=_prune_all)
    basics.settings("/user/aaa", **{"use-radius": FALSE})
    basics.table("/radius", ("address",), [], prune=_prune_all)
    basics.settings("/ip/smb", enabled="no")
    basics.table("/ip/smb/users", ("name",), [], prune=_prune_all)
    basics.settings("/ip/traffic-flow", enabled=FALSE)
    basics.table("/ip/traffic-flow/target", ("dst-address",), [], prune=_prune_all)
    basics.settings(
        "/snmp",
        contact="admin@foxden.network",
        enabled=TRUE,
        location="Server room",
        **{"trap-generators": ""},
    )
    basics.table(
        "/snmp/community",
        ("default",),
        [{"default": TRUE, "disabled": TRUE}],
        can_add=False,
    )
    basics.table(
        "/snmp/community",
        ("name",),
        [{"name": snmp_community, "addresses": "::/0"}],
        prune=_prune_all,
    )
    basics.settings(
        "/tool/e-mail",
        **{
            "from": f"{name}@foxden.network",
            "server": FOXMAIL_CONTAINER.ipv4(CONTAINER_HOST),
            "port": "2525",
        },
    )
    basics.table(
        "/user/group",
        ("name",),
        [
            {
                "name": "monitoring",
                "policy": "read,api,!local,!telnet,!ssh,!ftp,!reboot,!write,!policy,!test,!winbox,!password,!web,!sniff,!sensitive,!romon,!rest-api",
            },
            {
                "name": "vpn-portal",
                "comment": "foxden-vpn-portal",
                "policy": "read,write,sensitive,api,!local,!telnet,!ssh,!ftp,!reboot,!policy,!test,!winbox,!password,!web,!sniff,!romon,!rest-api",
            },
        ],
    )
    return basics


def load_snmp_community() -> str:
    secrets = json_loads(
        check_output(["sops", "decrypt", "--output-type", "json", SECRETS_PATH])
    )
    return secrets["SNMP_COMMUNITY"]


def refresh_basics() -> None:
    plan = load_plan()
    snmp_community = load_snmp_community()
    blocked = load_blocked_networks()
    for router in ROUTERS:
        basics = make_internal_basics(plan, router, snmp_community, blocked)
        refresh_basics_router(basics, router)
