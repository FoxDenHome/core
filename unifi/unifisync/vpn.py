"""WireGuard on the gateway, replacing the routers' wg-vpn, wg-s2s and
wg-cghmn. A tunnel is a network (rest/networkconf), the peers of a WireGuard
server are v2 wireguard/<network>/users, and the route into cghmn is a static
route (rest/routing).

  wg-vpn    WireGuard server for the VPN portal's clients. Its peers belong to
            foxden-vpn-portal and are never touched here.
  wg-s2s    WireGuard server for icefox. Its allowed IPs are the subnets
            behind it, which UniFi routes there.
  wg-cghmn  WireGuard client into cghmn, with 100.64.0.0/10 routed over it.

The tunnel addresses come from the addressing plan (routers.json), the peers
from below (they were set by hand on the routers). The private keys and
cghmn's preshared key come from unifi/secrets/wireguard.yaml (sops), the
routers' own, so no peer needs new keys. They're only sent when a tunnel is
created: a tunnel is never re-keyed, and without the secrets file the tunnels
aren't created at all (UniFi would make up keys nobody knows).

WireGuard tunnels, peers of wg-s2s and static routes nix doesn't declare are
deleted.
"""

import json
from dataclasses import dataclass
from ipaddress import ip_interface
from pathlib import Path
from subprocess import check_output
from typing import Any

from . import sync
from .api import Console

SECRETS_PATH = Path(__file__).resolve().parent.parent / "secrets" / "wireguard.yaml"

TUNNEL_KIND = "wireguard"
PEER_KIND = "wireguard peer"
ROUTE_KIND = "static route"
TUNNEL_TYPES = ("wireguard-server", "wireguard-client")
# Fields holding keys: sent on create, never compared or sent again
SECRET_FIELDS = ("x_wireguard_private_key", "wireguard_client_preshared_key")

# What wg-vpn's client configurations name as the endpoint ("Alternate
# Address for Clients"), instead of the WAN address. vpn is a CNAME to wan,
# which the gateway's DDNS keeps current.
VPN_ENDPOINT = "vpn.foxden.network"

CGHMN_ROUTE = "100.64.0.0/10"
# cghmn's resolver. A manual WireGuard client needs a DNS server
# (api.err.WireguardMissingInterfaceDns), unused with vpn_client_pull_dns off.
CGHMN_DNS = "100.64.12.1"


@dataclass(frozen=True)
class Peer:
    name: str
    public_key: str
    address: str
    address6: str
    routes: tuple[str, ...] = ()


# The routers' wg-s2s peers. Their endpoints dial in, so only keys and
# addresses matter here.
S2S_PEERS = [
    Peer(
        name="icefox",
        public_key="KCUPqyxD6SeyIH8UfCCW2vYnd3tAAiSnpsrNkS1oK2M=",
        address="10.99.2.2",
        address6="fd2c:f4cb:63be::a63:202",
        routes=("10.99.12.0/24", "fd2c:f4cb:63be::a63:c00/120"),
    ),
]

CGHMN_PEER = {
    "wireguard_client_peer_ip": "wg-admin.cursedsilicon.net",
    "wireguard_client_peer_port": 42070,
    "wireguard_client_peer_public_key": "k/QiJIbMakMKgTCHVt8/D+8k4DzRVM6U33F3gMZfRUg=",
}


def load_secrets() -> dict[str, str] | None:
    """The tunnels' keys, or None without the secrets file"""
    if not SECRETS_PATH.exists():
        return None
    out = check_output(
        ["sops", "decrypt", "--output-type", "json", str(SECRETS_PATH)], text=True
    )
    secrets: dict[str, str] = json.loads(out)
    return secrets


def _address(plan: dict[str, Any], interface: str, version: int) -> str | None:
    """The primary router's address on interface, as host/prefix"""
    for extra in plan["routers"]["router"]["addresses"]:
        iface = ip_interface(extra["address"])
        if extra["interface"] != interface or iface.version != version:
            continue
        # Skip the shared /32 next to the router's own s2s address
        if iface.network.prefixlen == iface.max_prefixlen:
            continue
        address: str = extra["address"]
        return address
    return None


# The subnet UniFi gets for each WireGuard server, narrower than the
# routers' (routers.nix):
#   - no IPv4 subnet wider than a /20 (api.err.RemoteUserVpnRangeExceeded)
#   - a peer's own address must be inside it (UserIpDoesNotBelongToNetwork)
#     and its allowed IPs must not overlap it (UserAllowedIpConflictNetwork)
# wg-vpn's /20 holds the portal's pool 10.100.10.0/24. wg-s2s's /21
# (10.99.0.0-10.99.7.255, ::a63:0-::a63:7ff) holds icefox (10.99.2.2) but
# not the 10.99.12.0/24 behind it.
SERVER_PREFIXES = {
    ("wg-vpn", 4): 20,
    ("wg-s2s", 4): 21,
    ("wg-s2s", 6): 117,
}


def server_subnet(plan: dict[str, Any], interface: str, version: int) -> str | None:
    """A WireGuard server's address as host/prefix, narrowed to
    SERVER_PREFIXES"""
    address = _address(plan, interface, version)
    prefix = SERVER_PREFIXES.get((interface, version))
    if address is None or prefix is None:
        return address
    iface = ip_interface(address)
    if iface.network.prefixlen >= prefix:
        return address
    return f"{iface.ip}/{prefix}"


def tunnel_networks(plan: dict[str, Any]) -> list[str]:
    """The subnets of both WireGuard servers and what's routed behind them,
    for the firewall"""
    out = []
    for interface in ("wg-vpn", "wg-s2s"):
        for version in (4, 6):
            address = server_subnet(plan, interface, version)
            if address:
                out.append(str(ip_interface(address).network))
    for peer in S2S_PEERS:
        out += peer.routes
    return out


def desired_tunnels(
    plan: dict[str, Any], secrets: dict[str, str] | None
) -> dict[str, dict[str, Any]]:
    """name => networkconf fields"""

    def server(name: str, port: int, key: str) -> dict[str, Any]:
        body: dict[str, Any] = {
            "name": name,
            "purpose": "remote-user-vpn",
            "vpn_type": "wireguard-server",
            "enabled": True,
            "local_port": port,
            "wireguard_interface": "wan",
            "ip_subnet": server_subnet(plan, name, 4),
        }
        ipv6 = server_subnet(plan, name, 6)
        if ipv6:
            body["ipv6_subnet"] = ipv6
        if secrets is not None:
            body["x_wireguard_private_key"] = secrets[key]
        return body

    cghmn: dict[str, Any] = {
        "name": "wg-cghmn",
        "purpose": "vpn-client",
        "vpn_type": "wireguard-client",
        "enabled": True,
        "wireguard_client_mode": "manual",
        **CGHMN_PEER,
        "wireguard_client_preshared_key_enabled": True,
        "ip_subnet": _address_any(plan, "wg-cghmn"),
        "vpn_client_default_route": False,
        "vpn_client_pull_dns": False,
        "dhcpd_dns_1": CGHMN_DNS,
    }
    if secrets is not None:
        cghmn["x_wireguard_private_key"] = secrets["WG_CGHMN_PRIVATE_KEY"]
        cghmn["wireguard_client_preshared_key"] = secrets["WG_CGHMN_PRESHARED_KEY"]

    return {
        "wg-vpn": {
            **server("wg-vpn", 13231, "WG_VPN_PRIVATE_KEY"),
            "vpn_client_configuration_remote_ip_override_enabled": True,
            "vpn_client_configuration_remote_ip_override": VPN_ENDPOINT,
        },
        "wg-s2s": server("wg-s2s", 13232, "WG_S2S_PRIVATE_KEY"),
        "wg-cghmn": cghmn,
    }


def _address_any(plan: dict[str, Any], interface: str) -> str | None:
    for extra in plan["routers"]["router"]["addresses"]:
        if extra["interface"] == interface:
            address: str = extra["address"]
            return address
    return None


def desired_peers() -> dict[str, dict[str, Any]]:
    return {
        peer.name: {
            "name": peer.name,
            "public_key": peer.public_key,
            "interface_ip": peer.address,
            "interface_ipv6": peer.address6,
            "allowed_ips": list(peer.routes),
        }
        for peer in S2S_PEERS
    }


def desired_routes(cghmn_id: str | None) -> dict[str, dict[str, Any]]:
    route: dict[str, Any] = {
        "name": "cghmn",
        "enabled": True,
        "type": "static-route",
        "static-route_type": "interface-route",
        "static-route_network": CGHMN_ROUTE,
    }
    if cghmn_id is not None:
        route["static-route_interface"] = cghmn_id
    return {"cghmn": route}


def _without_secrets(body: dict[str, Any]) -> dict[str, Any]:
    return {k: v for k, v in body.items() if k not in SECRET_FIELDS}


@dataclass
class Context:
    plan: dict[str, Any]
    secrets: dict[str, str] | None


def _live_tunnels(client: Console) -> dict[str, tuple[str, dict[str, Any]]]:
    return {
        n["name"]: (n["_id"], n)
        for n in client.classic("GET", "rest/networkconf")
        if n.get("vpn_type") in TUNNEL_TYPES
    }


def plan(client: Console, routers_plan: dict[str, Any]) -> tuple[sync.Plan, Context]:
    secrets = load_secrets()
    result = sync.Plan()
    wanted = desired_tunnels(routers_plan, secrets)
    live = _live_tunnels(client)

    compare = {name: _without_secrets(body) for name, body in wanted.items()}
    for change in sync.reconcile(TUNNEL_KIND, compare, live, set(live)):
        if change.action == sync.CREATE:
            if secrets is None:
                result.warnings.append(
                    f"not creating {change.key}: {SECRETS_PATH.name} is missing"
                )
                continue
            change.body = wanted[change.key]
        result.changes.append(change)

    # Peers and the route hang off tunnels that may not exist yet. They're
    # planned again right before applying, once the tunnels are there.
    s2s = live.get("wg-s2s")
    if s2s is not None:
        result.extend(plan_peers(client, s2s[0]))
    elif secrets is not None:
        for name in desired_peers():
            result.changes.append(sync.Change(PEER_KIND, sync.CREATE, name, {}))

    cghmn = live.get("wg-cghmn")
    if cghmn is not None or secrets is not None:
        result.extend(plan_routes(client, cghmn[0] if cghmn else None))
    return result, Context(routers_plan, secrets)


def plan_peers(client: Console, network_id: str) -> sync.Plan:
    live = {
        p["name"]: (p["_id"], p)
        for p in client.v2("GET", f"wireguard/{network_id}/users") or []
    }
    changes = sync.reconcile(PEER_KIND, desired_peers(), live, set(live))
    for change in changes:
        assert change.body is not None
        change.body = {**change.body, "network_id": network_id}
        if change.entity_id is not None:
            change.body["_id"] = change.entity_id
    return sync.Plan(changes)


def plan_routes(client: Console, cghmn_id: str | None) -> sync.Plan:
    live = {
        r.get("name", r["_id"]): (r["_id"], r)
        for r in client.classic("GET", "rest/routing")
        if r.get("type") == "static-route" and not r.get("attr_no_delete")
    }
    return sync.Plan(
        sync.reconcile(ROUTE_KIND, desired_routes(cghmn_id), live, set(live))
    )


def apply(client: Console, change: sync.Change, _: Context) -> None:
    assert change.body is not None
    if change.kind == TUNNEL_KIND:
        if change.action == sync.CREATE:
            client.classic("POST", "rest/networkconf", change.body)
        elif change.action == sync.UPDATE:
            assert change.entity_id is not None
            body = _without_secrets(change.body)
            client.classic("PUT", f"rest/networkconf/{change.entity_id}", body)
        else:
            assert change.entity_id is not None
            client.classic("DELETE", f"rest/networkconf/{change.entity_id}")
        return

    if change.kind == PEER_KIND:
        network_id = change.body.get("network_id")
        if network_id is None:
            # Planned before wg-s2s existed
            network_id = _live_tunnels(client)["wg-s2s"][0]
            change.body = {**desired_peers()[change.key], "network_id": network_id}
        path = f"wireguard/{network_id}/users"
        if change.action == sync.CREATE:
            client.v2("POST", f"{path}/batch", [change.body])
        elif change.action == sync.UPDATE:
            client.v2("PUT", f"{path}/batch", [change.body])
        else:
            client.v2("POST", f"{path}/batch_delete", [change.entity_id])
        return

    body = dict(change.body)
    if "static-route_interface" not in body and change.action != sync.DELETE:
        # Planned before wg-cghmn existed
        body["static-route_interface"] = _live_tunnels(client)["wg-cghmn"][0]
    if change.action == sync.CREATE:
        client.classic("POST", "rest/routing", body)
    elif change.action == sync.UPDATE:
        assert change.entity_id is not None
        client.classic("PUT", f"rest/routing/{change.entity_id}", body)
    else:
        assert change.entity_id is not None
        client.classic("DELETE", f"rest/routing/{change.entity_id}")


def sort_key(change: sync.Change) -> int:
    """Tunnels before what hangs off them"""
    return {TUNNEL_KIND: 0, PEER_KIND: 1, ROUTE_KIND: 2}[change.kind]
