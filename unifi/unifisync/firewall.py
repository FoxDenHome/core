"""Firewall policies from the forward rules in nix (flake output
firewall.json.router).

The MikroTik ruleset rejected forwarded traffic between VLANs and into the
tunnels unless a rule allowed it, and let every VLAN out to the internet.
UniFi's built-in policies allow Internal -> Internal (the VLANs) and
Internal -> VPN (the WireGuard servers, vpn.py), so ours go before them in
both zone pairs and end with a reject, mirroring the MikroTik's default rules
around the nix ones:

  ICMP / ICMPv6 allowed, then the nix rules, then everything to cghmn
  (100.64.0.0/10) allowed, then new connections rejected.

A rule's destination picks its pair. Rules without one go in both, like the
MikroTik applied them to all forwarded traffic. Traffic from the tunnels into
the VLANs is left to UniFi's VPN -> Internal default (allowed), as the routers
accepted everything from wg-vpn.

Rules that only differ by destination port are merged into one policy. Each
policy's name ends in a hash of its content, so a changed rule is a new policy
and an unchanged one is never touched. Every user-defined policy nix doesn't
know is deleted, in every zone pair: change the firewall in nix, not the UI.

New connections from the internet out of the networks of blocklists.py are
blocked External -> Internal, ahead of the policies the console derives from
the port forwards. Those policies match a network list, which is created
before them; until it exists their body names it with PENDING_GROUP.
"""

import hashlib
import json
from dataclasses import dataclass, replace
from ipaddress import ip_interface, ip_network
from typing import Any

from . import blocklists, sync, vpn, zones
from .api import ApiError, Client

KIND = "firewall"
ORDER_KIND = "firewall order"
RESOURCE = "firewall-policies"

IPV4 = "IPV4"
IPV6 = "IPV6"
BOTH = "BOTH"

ACTIONS = {"accept": "ALLOW", "drop": "BLOCK", "reject": "REJECT"}
# Protocols each IP version takes
PROTOCOLS = {
    IPV4: {"tcp", "udp", "icmp", "gre", "esp"},
    IPV6: {"tcp", "udp", "icmpv6", "gre", "esp"},
    BOTH: {"tcp", "udp", "gre", "esp"},
}
CGHMN = "100.64.0.0/10"
# ip_group_id of a policy whose network list doesn't exist yet
PENDING_GROUP = "pending:"
NAME_LABEL_MAX = 40
DESCRIPTION_MAX = 250

# Answered NXDOMAIN by the MikroTik DNS. UniFi DNS can't do that, so the
# traffic is blocked instead.
BLOCKED_DOMAINS = [
    "lunapixel.gg",
    "playstation.net",
    "playstation.com",
    "playstation.org",
    "scea.com",
    "sie-rd.com",
    "sonyentertainmentnetwork.com",
]


@dataclass(frozen=True)
class Rule:
    family: str
    action: str
    protocol: str | None = None
    source: str | None = None
    destination: str | None = None
    srcport: str | None = None
    dstports: tuple[str, ...] = ()
    comments: tuple[str, ...] = ()
    # Zone pair, by built-in zone key
    source_zone: str = zones.INTERNAL
    destination_zone: str = zones.INTERNAL
    domains: tuple[str, ...] = ()
    connection_states: tuple[str, ...] = ()
    # Network list (blocklists.py) the source matches, by name
    source_group: str | None = None


def _family(address: str) -> str:
    return IPV6 if ":" in address else IPV4


def _port(value: Any) -> str | None:
    return None if value in (None, "") else str(value)


def normalize(raw: dict[str, Any]) -> Rule | str:
    """A nix rule as a Rule, or why it can't be one"""
    label = raw.get("comment") or json.dumps(raw, sort_keys=True)
    if raw.get("table") != "filter" or raw.get("chain") != "forward":
        return f"{label}: only filter/forward rules map onto policies"
    action = ACTIONS.get(raw.get("action", ""))
    if action is None:
        return f"{label}: action {raw.get('action')} has no policy equivalent"
    source = raw.get("source") or None
    destination = raw.get("destination") or None
    families = {_family(a) for a in (source, destination) if a}
    if len(families) > 1:
        return f"{label}: mixes IPv4 and IPv6"
    family = families.pop() if families else BOTH
    dstport = _port(raw.get("dstport"))
    return Rule(
        family=family,
        action=action,
        protocol=raw.get("protocol") or None,
        source=source,
        destination=destination,
        srcport=_port(raw.get("srcport")),
        dstports=(dstport,) if dstport else (),
        comments=(raw["comment"],) if raw.get("comment") else (),
    )


def merge_ports(rules: list[Rule]) -> list[Rule]:
    """Merges rules that only differ by destination port. Only within runs of
    one action, so the order between allows and blocks holds."""
    out: list[Rule] = []
    run: dict[tuple[Any, ...], Rule] = {}
    run_action: str | None = None
    for rule in rules:
        if rule.action != run_action:
            out += run.values()
            run = {}
            run_action = rule.action
        key = (
            rule.family,
            rule.protocol,
            rule.source,
            rule.destination,
            rule.srcport,
            bool(rule.dstports),
        )
        prev = run.get(key)
        if prev is None:
            run[key] = rule
            continue
        ports = prev.dstports + tuple(
            p for p in rule.dstports if p not in prev.dstports
        )
        comments = prev.comments + tuple(
            c for c in rule.comments if c not in prev.comments
        )
        run[key] = replace(prev, dstports=ports, comments=comments)
    out += run.values()
    return out


def _ip(address: str) -> str:
    iface = ip_interface(address)
    if iface.network.prefixlen == iface.max_prefixlen:
        return str(iface.ip)
    return str(iface.network)


def _endpoint(
    zone_id: str,
    address: str | None,
    ports: tuple[str, ...],
    group_id: str | None = None,
) -> dict[str, Any]:
    out: dict[str, Any] = {
        "zone_id": zone_id,
        "matching_target": "ANY",
        "port_matching_type": "ANY",
        "match_opposite_ports": False,
    }
    if address is not None:
        out.update(
            matching_target="IP",
            matching_target_type="SPECIFIC",
            ips=[_ip(address)],
            match_opposite_ips=False,
        )
    if group_id is not None:
        out.update(
            matching_target="IP",
            matching_target_type="OBJECT",
            ip_group_id=group_id,
            match_opposite_ips=False,
        )
    if ports:
        out.update(port_matching_type="SPECIFIC", port=",".join(ports))
    return out


def _describe(rule: Rule) -> str:
    """A label for rules nix gave no comment, e.g. 10.2.11.1 tcp/445"""
    label = rule.destination or "any"
    if rule.protocol:
        label += f" {rule.protocol}"
        if rule.dstports:
            label += "/" + ",".join(rule.dstports)
    return label


def policy_body(
    rule: Rule, zone_ids: dict[str, str], group_ids: dict[str, str] | None = None
) -> dict[str, Any] | str:
    """The policy for rule, or why there can't be one. group_ids: network
    list name => id, for the lists that exist."""
    if rule.protocol is not None:
        if rule.protocol not in PROTOCOLS[rule.family]:
            return f"protocol {rule.protocol} has no {rule.family} policy equivalent"
    elif rule.dstports or rule.srcport:
        return "ports without a protocol"

    destination = _endpoint(
        zone_ids[rule.destination_zone], rule.destination, rule.dstports
    )
    if rule.domains:
        destination.update(matching_target="WEB", web_domains=list(rule.domains))
    source = _endpoint(
        zone_ids[rule.source_zone],
        rule.source,
        (rule.srcport,) if rule.srcport is not None else (),
        # By name for the hash, the id goes in below
        PENDING_GROUP + rule.source_group if rule.source_group else None,
    )
    body: dict[str, Any] = {
        "enabled": True,
        "logging": False,
        "action": rule.action,
        "create_allow_respond": rule.action == "ALLOW",
        "ip_version": rule.family,
        "protocol": rule.protocol or "all",
        "match_opposite_protocol": False,
        "icmp_typename": "ANY",
        "icmp_v6_typename": "ANY",
        "connection_state_type": "CUSTOM" if rule.connection_states else "ALL",
        "connection_states": list(rule.connection_states),
        "match_ip_sec": False,
        "schedule": {"mode": "ALWAYS"},
        "source": source,
        "destination": destination,
    }
    digest = hashlib.sha256(
        json.dumps(
            {**body, "zones": [rule.source_zone, rule.destination_zone]},
            sort_keys=True,
        ).encode()
    ).hexdigest()[:8]
    label = rule.comments[0] if rule.comments else _describe(rule)
    if len(rule.comments) > 1:
        label += f" +{len(rule.comments) - 1}"
    body["name"] = f"{label[:NAME_LABEL_MAX]} {digest}"
    body["description"] = ", ".join(rule.comments)[:DESCRIPTION_MAX]
    if rule.source_group and rule.source_group in (group_ids or {}):
        source["ip_group_id"] = (group_ids or {})[rule.source_group]
    return body


HEAD = [
    Rule(family=IPV4, action="ALLOW", protocol="icmp", comments=("icmp",)),
    Rule(family=IPV6, action="ALLOW", protocol="icmpv6", comments=("icmpv6",)),
]
TAIL = [
    Rule(family=IPV4, action="ALLOW", destination=CGHMN, comments=("cghmn",)),
    # Only new connections: replies to ones the other side opened pass
    Rule(
        family=BOTH,
        action="REJECT",
        comments=("default reject",),
        connection_states=("NEW", "INVALID"),
    ),
]
# Zones whose traffic from Internal nix rules, in this order
DESTINATION_ZONES = (zones.INTERNAL, zones.VPN)
EXTRA = [
    Rule(
        family=BOTH,
        # Reject, not drop: consoles (PS4) wait out a timeout on every
        # silently dropped connection instead of failing fast
        action="REJECT",
        destination_zone=zones.EXTERNAL,
        domains=tuple(BLOCKED_DOMAINS),
        comments=("blocked domains",),
    ),
]


def blocked_rules(names: list[str]) -> list[Rule]:
    """External -> Internal blocks of the networks lists, new connections only
    (replies to the LAN's own connections pass)"""
    return [
        Rule(
            family=IPV4,
            action="BLOCK",
            source_zone=zones.EXTERNAL,
            destination_zone=zones.INTERNAL,
            source_group=name,
            connection_states=("NEW",),
            comments=(f"blocked {name}",),
        )
        for name in names
    ]


def managed_networks(routers_plan: dict[str, Any]) -> list[tuple[Any, str]]:
    """(network, zone) for every subnet the gateway has"""
    nets = []
    for vlan in routers_plan["vlans"]:
        for family in ("ipv4", "ipv6"):
            if vlan[family] is not None:
                nets.append((ip_network(vlan[family]["network"]), zones.INTERNAL))
    for net in vpn.tunnel_networks(routers_plan):
        nets.append((ip_network(net), zones.VPN))
    return nets


def zones_of(address: str, networks: list[tuple[Any, str]]) -> list[str]:
    """The zones address reaches into, in DESTINATION_ZONES order. A
    supernet (fd2c:f4cb:63be::a00:0/104 spanning the tunnels) reaches every
    zone it overlaps."""
    net = ip_interface(address).network
    found = {
        zone
        for candidate, zone in networks
        if net.version == candidate.version and net.overlaps(candidate)
    }
    return [zone for zone in DESTINATION_ZONES if zone in found]


def desired_rules(
    raw_rules: list[dict[str, Any]], routers_plan: dict[str, Any]
) -> tuple[list[Rule], list[str]]:
    """Every policy in order, and warnings for the rules left out"""
    networks = managed_networks(routers_plan)
    warnings: list[str] = []
    rules: dict[str, list[Rule]] = {zone: [] for zone in DESTINATION_ZONES}
    for raw in raw_rules:
        if raw.get("table") == "nat":
            # Port forwards, see portforwards.py
            continue
        rule = normalize(raw)
        if isinstance(rule, str):
            warnings.append(f"skipped {rule}")
            continue
        if rule.destination is None:
            for zone in DESTINATION_ZONES:
                rules[zone].append(replace(rule, destination_zone=zone))
            continue
        reached = zones_of(rule.destination, networks)
        if not reached:
            label = rule.comments[0] if rule.comments else rule.destination
            warnings.append(
                f"skipped {label}: {rule.destination} is on no UniFi network"
            )
        for zone in reached:
            rules[zone].append(replace(rule, destination_zone=zone))
    out: list[Rule] = []
    for zone in DESTINATION_ZONES:
        defaults = [replace(r, destination_zone=zone) for r in HEAD + TAIL]
        out += defaults[: len(HEAD)] + merge_ports(rules[zone]) + defaults[len(HEAD) :]
    return out + EXTRA, warnings


def desired(
    rules: list[Rule],
    zone_ids: dict[str, str],
    group_ids: dict[str, str] | None = None,
) -> tuple[dict[str, dict[str, Any]], dict[tuple[str, str], list[str]], list[str]]:
    """name => body, the order of names per zone pair, and warnings"""
    bodies: dict[str, dict[str, Any]] = {}
    order: dict[tuple[str, str], list[str]] = {}
    warnings: list[str] = []
    for rule in rules:
        body = policy_body(rule, zone_ids, group_ids)
        if isinstance(body, str):
            label = rule.comments[0] if rule.comments else "rule"
            warnings.append(f"skipped {label}: {body}")
            continue
        if body["name"] in bodies:
            continue
        bodies[body["name"]] = body
        pair = (zone_ids[rule.source_zone], zone_ids[rule.destination_zone])
        order.setdefault(pair, []).append(body["name"])
    return bodies, order, warnings


@dataclass
class Context:
    """What applying the ordering needs once the policies exist"""

    order: dict[tuple[str, str], list[str]]
    zone_names: dict[str, str]


def _pair(policy: dict[str, Any]) -> tuple[str, str]:
    return (
        policy.get("source", {}).get("zone_id", ""),
        policy.get("destination", {}).get("zone_id", ""),
    )


def _strangers(policies: list[dict[str, Any]], names: set[str]) -> list[str]:
    """Policies the console derived from other config, in their order"""
    return [
        p["_id"]
        for p in sorted(policies, key=lambda p: p.get("index", 0))
        if p.get("origin_type") and p.get("name") not in names
    ]


def current_order(
    policies: list[dict[str, Any]], pair: tuple[str, str]
) -> tuple[list[str], list[str]]:
    """The ids of the non-predefined policies of a zone pair, before and
    after the predefined ones"""
    in_pair = [p for p in policies if _pair(p) == pair]
    predefined = [p.get("index", 0) for p in in_pair if p.get("predefined")]
    first = min(predefined, default=None)
    before: list[str] = []
    after: list[str] = []
    for p in sorted(in_pair, key=lambda p: p.get("index", 0)):
        if p.get("predefined"):
            continue
        if first is None or p.get("index", 0) < first:
            before.append(p["_id"])
        else:
            after.append(p["_id"])
    return before, after


def plan(
    client: Client,
    raw_rules: list[dict[str, Any]],
    routers_plan: dict[str, Any],
    blocked: dict[str, list[str]] | None = None,
) -> tuple[sync.Plan, Context]:
    """blocked: network list name => members (blocklists.load())"""
    blocked = blocked or {}
    zone_ids = {
        key: zones.find(client, key)["_id"]
        for key in (zones.INTERNAL, zones.EXTERNAL, zones.VPN)
    }
    rules, warnings = desired_rules(raw_rules, routers_plan)
    rules += blocked_rules(list(blocked))
    group_ids = {
        name: g["_id"] for name, g in blocklists.live(client).items() if name in blocked
    }
    bodies, order, more = desired(rules, zone_ids, group_ids)
    result = sync.Plan(warnings=warnings + more)

    policies = [p for p in client.v2("GET", RESOURCE) or [] if not p.get("predefined")]
    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for policy in policies:
        name = policy.get("name", "")
        if name in live or name not in bodies:
            if policy.get("origin_type"):
                # Derived from other config (port forwards, ...), not ours
                continue
            # Duplicates and strangers are deleted
            name = f"{name} [{policy['_id']}]"
        live[name] = (policy["_id"], policy)
    result.changes = blocklists.plan(client, blocked) + sync.reconcile(
        KIND, bodies, live, set(live)
    )

    zone_names = {v: k for k, v in zone_ids.items()}
    pending = {c.key for c in result.changes if c.action == sync.CREATE}
    ids = {name: entity_id for name, (entity_id, _) in live.items()}
    for pair, names in order.items():
        in_pair = [p for p in policies if _pair(p) == pair]
        wanted = [ids.get(name) for name in names] + _strangers(in_pair, set(names))
        before, after = current_order(policies, pair)
        if set(names) & pending or before != wanted or after:
            result.changes.append(
                sync.Change(
                    ORDER_KIND,
                    sync.UPDATE,
                    f"{zone_names[pair[0]]} -> {zone_names[pair[1]]}",
                    {"source": pair[0], "destination": pair[1]},
                )
            )
    return result, Context(order, zone_names)


def sort_key(change: sync.Change) -> tuple[int, int]:
    """Network lists first, new policies before deleting old ones (no gap),
    the ordering last"""
    kinds = {blocklists.KIND: 0, KIND: 1, ORDER_KIND: 2}
    rank = {sync.CREATE: 0, sync.UPDATE: 1, sync.DELETE: 2}
    return kinds[change.kind], rank[change.action]


def _resolve_group(client: Client, body: dict[str, Any]) -> dict[str, Any]:
    """body with a PENDING_GROUP network list swapped for its id, now that
    the list exists"""
    group = body["source"].get("ip_group_id", "")
    if not group.startswith(PENDING_GROUP):
        return body
    name = group.removeprefix(PENDING_GROUP)
    found = blocklists.live(client).get(name)
    if found is None:
        raise ApiError(f"network list {name} not found")
    return {**body, "source": {**body["source"], "ip_group_id": found["_id"]}}


def apply(client: Client, change: sync.Change, context: Context) -> None:
    if change.kind == blocklists.KIND:
        blocklists.apply(client, change)
        return
    if change.kind == ORDER_KIND:
        assert change.body is not None
        pair = (change.body["source"], change.body["destination"])
        policies = [
            p
            for p in client.v2("GET", RESOURCE) or []
            if not p.get("predefined") and _pair(p) == pair
        ]
        names = context.order[pair]
        ids = {p["name"]: p["_id"] for p in policies if p.get("name") in names}
        before = [ids[name] for name in names] + _strangers(policies, set(names))
        client.v2(
            "PUT",
            f"{RESOURCE}/batch-reorder",
            {
                "before_predefined_ids": before,
                "after_predefined_ids": [],
                "source_zone_id": pair[0],
                "destination_zone_id": pair[1],
            },
        )
        return
    if change.action == sync.CREATE:
        assert change.body is not None
        client.v2("POST", RESOURCE, _resolve_group(client, change.body))
    elif change.action == sync.UPDATE:
        assert change.body is not None and change.entity_id is not None
        body = {**_resolve_group(client, change.body), "_id": change.entity_id}
        client.v2("PUT", f"{RESOURCE}/{change.entity_id}", body)
    else:
        assert change.entity_id is not None
        client.v2("POST", f"{RESOURCE}/batch-delete", [change.entity_id])
