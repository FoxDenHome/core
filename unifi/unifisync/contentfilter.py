"""DNS block lists (v2 content-filtering, the UI's CyberSecure "Content
Filtering"): the domains the MikroTik DNS answered NXDOMAIN for, on the
networks of NETWORKS only.

A rule makes the console start a CoreDNS (/run/utm/coredns_config.conf) and
DNAT every DNS query (port 53, UDP and TCP, IPv4 and IPv6) from its networks
into it, whichever server the query was sent to. A blocked name and every name
under it gets A 0.0.0.0 and AAAA :: (TTL 3600), other types an empty answer,
so connections fail at once. Everything else goes on to the console's own
dnsmasq, and the console exempts the names it serves itself (static DNS,
forward domains). Each block is logged to /var/log/ulog/content_filtering.log
on the console. Clients using DoH or DoT get past it.

A rule needs at least one category. CATEGORIES is the UI's "Ad Blocking"
toggle (ADVERTISEMENT): StevenBlack's unified hosts list (ads and malware),
which the console downloads for free and matches locally. Every other category
is "Enhanced" filtering, which needs a CyberSecure subscription: the UI then
refuses to save the rule.

Every rule nix doesn't know is deleted, except the ones a cloud template
manages (which the console won't let anyone change).
"""

from typing import Any

from . import networks, sync
from .api import Client

KIND = "content filter"
RESOURCE = "content-filtering"
NAME = "blocked domains"

# Network names (routers.json vlans) the block applies to
NETWORKS = ["retro"]
# Answered NXDOMAIN by the MikroTik DNS
BLOCKED_DOMAINS = [
    "playstation.net",
    "playstation.com",
    "playstation.org",
    "scea.com",
    "sie-rd.com",
    "sonyentertainmentnetwork.com",
]
# The UI's "Ad Blocking" toggle
CATEGORIES = ["ADVERTISEMENT"]


def desired(network_ids: list[str]) -> dict[str, Any]:
    return {
        "name": NAME,
        "enabled": True,
        "network_ids": sorted(network_ids),
        "client_macs": [],
        "categories": CATEGORIES,
        "block_list": BLOCKED_DOMAINS,
        "allow_list": [],
        "safe_search": [],
        "schedule": {"mode": "ALWAYS"},
    }


def plan(client: Client, routers_plan: dict[str, Any]) -> sync.Plan:
    p = sync.Plan()
    vlans = {v["name"]: str(v["vlanId"]) for v in routers_plan["vlans"]}
    live_networks = networks.fetch_live(client)
    ids: list[str] = []
    for name in NETWORKS:
        vlan = vlans.get(name)
        if vlan is None:
            p.warnings.append(f"network {name} is not in routers.json")
        elif vlan not in live_networks:
            # Created by the networks section, which apply runs first
            p.warnings.append(f"{name} has no network yet, left out of {NAME}")
        else:
            ids.append(live_networks[vlan][0])

    # The console refuses a rule without networks or clients
    wanted = {NAME: desired(ids)} if ids else {}
    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for rule in client.v2("GET", RESOURCE) or []:
        if rule.get("cloud_template"):
            continue
        key = rule.get("name", "")
        if key in live:
            key = f"{key} [{rule['_id']}]"
        live[key] = (rule["_id"], rule)
    p.changes = sync.reconcile(KIND, wanted, live, set(live))
    return p


def apply(client: Client, change: sync.Change) -> None:
    if change.action == sync.CREATE:
        client.v2("POST", f"{RESOURCE}/create", change.body)
    elif change.action == sync.UPDATE:
        assert change.body is not None and change.entity_id is not None
        body = {**change.body, "_id": change.entity_id}
        client.v2("PUT", f"{RESOURCE}/{change.entity_id}", body)
    else:
        client.v2("DELETE", f"{RESOURCE}/{change.entity_id}")
