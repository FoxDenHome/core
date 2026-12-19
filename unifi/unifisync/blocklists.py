"""Networks whose new connections from the internet are dropped, read from the
crawler lists of the Anubis release nix runs (flake output anubisSrc). Each
becomes a UniFi network list (a classic firewall group, Settings > Profiles >
Network Lists in the UI), which firewall.py blocks External -> Internal, so
in front of foxIngress and every other port forward. Outbound connections to
them keep working.

UniFi has no ASN or provider blocking, only Region Blocking by country, which
doesn't fit clouds spread over every region.

Only IPv4: without public IPv6 at home nothing reaches the LAN from the
internet over IPv6. Lists are matched by name and only the ones named here
are touched; other network lists are left alone.
"""

from ipaddress import ip_network
from typing import Any

from . import nix, sync
from .api import Console

KIND = "network list"
RESOURCE = "rest/firewallgroup"
GROUP_TYPE = "address-group"

# Network list name => list in the Anubis source
ANUBIS_LISTS = {"alibaba-cloud": "data/crawlers/alibaba-cloud.yaml"}


def parse(text: str) -> list[str]:
    """The remote_addresses of an Anubis bot rule file. The crawler lists are
    plain YAML (one `- <cidr>` per line), so no YAML parser is needed."""
    networks: list[str] = []
    in_addresses = False
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if stripped.startswith("remote_addresses:"):
            in_addresses = True
            continue
        if in_addresses and stripped.startswith("- "):
            value = stripped[2:].split("#", 1)[0].strip().strip("'\"")
            networks.append(str(ip_network(value, strict=False)))
            continue
        in_addresses = False
    return networks


def ipv4_members(networks: list[str]) -> list[str]:
    """IPv4 networks as the console keeps them (hosts without /32), sorted"""
    out = set()
    for value in networks:
        net = ip_network(value)
        if net.version != 4:
            continue
        out.add(str(net.network_address) if net.prefixlen == 32 else str(net))
    return sorted(out, key=lambda v: ip_network(v))


def load() -> dict[str, list[str]]:
    """Network list name => its IPv4 members"""
    src = nix.build("anubisSrc")
    blocked: dict[str, list[str]] = {}
    for name, path in ANUBIS_LISTS.items():
        members = ipv4_members(parse((src / path).read_text()))
        if not members:
            raise ValueError(f"No IPv4 networks in Anubis' {path}")
        blocked[name] = members
    return blocked


def live(client: Console) -> dict[str, dict[str, Any]]:
    """Network list name => the console's (address groups only)"""
    return {
        g["name"]: g
        for g in client.classic("GET", RESOURCE)
        if g.get("group_type") == GROUP_TYPE
    }


def plan(client: Console, blocked: dict[str, list[str]]) -> list[sync.Change]:
    current = live(client)
    changes: list[sync.Change] = []
    for name, members in blocked.items():
        body = {"name": name, "group_type": GROUP_TYPE, "group_members": members}
        group = current.get(name)
        if group is None:
            changes.append(sync.Change(KIND, sync.CREATE, name, body))
            continue
        have = set(group.get("group_members") or [])
        want = set(members)
        if have != want:
            diff = [f"+{len(want - have)}", f"-{len(have - want)}"]
            changes.append(
                sync.Change(
                    KIND, sync.UPDATE, name, {**group, **body}, group["_id"], diff
                )
            )
    return changes


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    if change.action == sync.CREATE:
        client.classic("POST", RESOURCE, change.body)
    elif change.action == sync.UPDATE:
        assert change.entity_id is not None
        client.classic("PUT", f"{RESOURCE}/{change.entity_id}", change.body)
