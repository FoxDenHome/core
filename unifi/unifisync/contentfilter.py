"""DNS block lists (v2 content-filtering, the UI's "Content Filtering"): one
rule per entry of RULES, each on its own networks.

A rule makes the console start a CoreDNS (/run/utm/coredns_config.conf) and
DNAT every DNS query (port 53, UDP and TCP, IPv4 and IPv6) from its networks
into it, whichever server the query was sent to. A blocked name and every name
under it gets A 0.0.0.0 and AAAA :: (TTL 3600), other types an empty answer,
so connections fail at once. Everything else goes on to the console's own
dnsmasq, and the console exempts the names it serves itself (static DNS,
forward domains). Each block is logged to /var/log/ulog/content_filtering.log
on the console. Clients using DoH or DoT get past it.

A rule needs at least one category. AD_BLOCKING is the UI's "Ad Blocking"
toggle (ADVERTISEMENT): StevenBlack's unified hosts list (ads and malware),
which the console downloads for free and matches locally. Every other category
is "Enhanced" filtering, which needs a CyberSecure subscription: the UI then
refuses to save the rule.

A network may be in only one rule: how the console combines two rules on the
same clients is untested.

Every rule nix doesn't know is deleted, except the ones a cloud template
manages (which the console won't let anyone change).
"""

from dataclasses import dataclass, field
from typing import Any

from . import networks, sync
from .api import Console

KIND = "content filter"
RESOURCE = "content-filtering"

# The UI's "Ad Blocking" toggle
AD_BLOCKING = "ADVERTISEMENT"


@dataclass(frozen=True)
class Rule:
    # Network names (routers.json vlans)
    networks: list[str]
    categories: list[str] = field(default_factory=lambda: [AD_BLOCKING])
    # Blocked with every name under them
    block_list: list[str] = field(default_factory=list)


# Firmware updates and online services of the consoles on retro and iot,
# which run jailbroken and offline and must not update themselves. The
# MikroTik DNS answered NXDOMAIN for the PlayStation ones on retro.
PLAYSTATION_DOMAINS = [
    "playstation.net",
    "playstation.com",
    "playstation.org",
    "scea.com",
    "sie-rd.com",
    "sonyentertainmentnetwork.com",
]

# Nintendo Switch: Atmosphere's default DNS MITM list (its hosts file),
# without nintendowifi.net, which the Wii and DS reach Wiimmfi through.
NINTENDO_DOMAINS = [
    "nintendo.com",
    "nintendo.net",
    "nintendo.jp",
    "nintendo.co.jp",
    "nintendo.co.uk",
    "nintendo-europe.com",
    "nintendo.es",
    "nintendo.co.kr",
    "nintendo.tw",
    "nintendo.com.hk",
    "nintendo.com.au",
    "nintendo.co.nz",
    "nintendo.at",
    "nintendo.be",
    "nintendods.cz",
    "nintendo.dk",
    "nintendo.de",
    "nintendo.fi",
    "nintendo.fr",
    "nintendo.gr",
    "nintendo.hu",
    "nintendo.it",
    "nintendo.nl",
    "nintendo.no",
    "nintendo.pt",
    "nintendo.ru",
    "nintendo.co.za",
    "nintendo.se",
    "nintendo.ch",
    "nintendoswitch.com",
    "nintendoswitch.com.cn",
    "nintendoswitch.cn",
]

RULES = {
    "blocked domains": Rule(
        networks=["retro", "iot"],
        block_list=PLAYSTATION_DOMAINS + NINTENDO_DOMAINS,
    ),
}


def desired(rule: Rule, network_ids: list[str]) -> dict[str, Any]:
    return {
        "enabled": True,
        "network_ids": sorted(network_ids),
        "client_macs": [],
        "categories": rule.categories,
        "block_list": rule.block_list,
        "allow_list": [],
        "safe_search": [],
        "schedule": {"mode": "ALWAYS"},
    }


def check(rules: dict[str, Rule]) -> None:
    """Refuses rules the console would reject or that overlap."""
    seen: dict[str, str] = {}
    for name, rule in rules.items():
        if not rule.categories:
            raise ValueError(f"content filter {name} needs a category")
        for network in rule.networks:
            if network in seen:
                raise ValueError(
                    f"network {network} is in content filters {seen[network]}"
                    f" and {name}"
                )
            seen[network] = name


def plan(
    client: Console, routers_plan: dict[str, Any], rules: dict[str, Rule] = RULES
) -> sync.Plan:
    check(rules)
    p = sync.Plan()
    vlans = {v["name"]: str(v["vlanId"]) for v in routers_plan["vlans"]}
    live_networks = networks.fetch_live(client)
    wanted: dict[str, dict[str, Any]] = {}
    for name, rule in rules.items():
        ids: list[str] = []
        for network in rule.networks:
            vlan = vlans.get(network)
            if vlan is None:
                p.warnings.append(f"network {network} is not in routers.json")
            elif vlan not in live_networks:
                # Created by the networks section, which apply runs first
                p.warnings.append(f"{network} has no network yet, left out of {name}")
            else:
                ids.append(live_networks[vlan][0])
        # The console refuses a rule without networks or clients
        if ids:
            wanted[name] = {"name": name, **desired(rule, ids)}

    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for rule in client.v2("GET", RESOURCE) or []:
        if rule.get("cloud_template"):
            continue
        key = rule.get("name", "")
        if key in live:
            key = f"{key} [{rule['_id']}]"
        live[key] = (rule["_id"], rule)
    changes = sync.reconcile(KIND, wanted, live, set(live))
    # Deletes first, so a network moving between rules is never in two at once
    p.changes = sorted(changes, key=lambda c: c.action != sync.DELETE)
    return p


def apply(client: Console, change: sync.Change) -> None:
    if change.action == sync.CREATE:
        client.v2("POST", f"{RESOURCE}/create", change.body)
    elif change.action == sync.UPDATE:
        assert change.body is not None and change.entity_id is not None
        body = {**change.body, "_id": change.entity_id}
        client.v2("PUT", f"{RESOURCE}/{change.entity_id}", body)
    else:
        client.v2("DELETE", f"{RESOURCE}/{change.entity_id}")
