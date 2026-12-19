"""The gateway's mDNS reflector (Settings, Networks, Global Network Settings,
Multicast DNS), so AirPlay, HomeKit, printers and the like are found across
the VLANs nix marks with mdns (routers.json, nix/modules/lib/routers.nix):
lan and iot.

Two parts, as Network 11 keeps them:

  - The site setting mdns (set/setting/mdns): mode all, every service type.
    The firewall, not the reflector, decides what may connect, and picking
    services would quietly break whatever one forgot (AirPlay alone
    announces several).
  - The global network config (v2 global/config/network):
    mdns_enabled_for some, with the networks. It carries unrelated settings
    too, so it is read, changed and written back whole. The setting's own
    enabled_for fields and each network's mdns_enabled only mirror it.
"""

from typing import Any

from . import networks, sync
from .api import Console

SETTING_KIND = "mdns setting"
SETTING_KEY = "mdns"
NETWORKS_KIND = "mdns networks"
NETWORKS_ENDPOINT = "global/config/network"


def mdns_vlans(routers_plan: dict[str, Any]) -> list[str]:
    """VLAN ids (as str, like networks.vlan_key) mDNS is reflected on"""
    return [str(v["vlanId"]) for v in routers_plan["vlans"] if v.get("mdns")]


def desired_setting() -> dict[str, Any]:
    return {"mode": "all"}


def desired_networks(ids: list[str]) -> dict[str, Any]:
    return {"mdns_enabled_for": "some", "mdns_enabled_for_network_ids": sorted(ids)}


def plan(client: Console, routers_plan: dict[str, Any]) -> sync.Plan:
    p = sync.Plan()

    wanted = desired_setting()
    live = next(
        (
            s
            for s in client.classic("GET", "get/setting")
            if s.get("key") == SETTING_KEY
        ),
        None,
    )
    if live is None:
        p.changes.append(sync.Change(SETTING_KIND, sync.CREATE, SETTING_KEY, wanted))
    else:
        diff = sync.differences(wanted, live)
        if diff:
            p.changes.append(
                sync.Change(
                    SETTING_KIND,
                    sync.UPDATE,
                    SETTING_KEY,
                    sync.merge(live, wanted),
                    live.get("_id"),
                    diff,
                )
            )

    live_networks = networks.fetch_live(client)
    ids = []
    for vlan in mdns_vlans(routers_plan):
        if vlan in live_networks:
            ids.append(live_networks[vlan][0])
        else:
            # Created by the networks section, which apply runs first
            p.warnings.append(f"VLAN {vlan} has no network yet, mDNS left out for it")
    wanted_networks = desired_networks(ids)
    config = client.v2("GET", NETWORKS_ENDPOINT) or {}
    current = dict(config)
    current["mdns_enabled_for_network_ids"] = sorted(
        config.get("mdns_enabled_for_network_ids") or []
    )
    diff = sync.differences(wanted_networks, current)
    if diff:
        p.changes.append(
            sync.Change(
                NETWORKS_KIND,
                sync.UPDATE,
                NETWORKS_ENDPOINT,
                sync.merge(config, wanted_networks),
                None,
                diff,
            )
        )
    return p


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    if change.kind == SETTING_KIND:
        body = {k: v for k, v in change.body.items() if k not in ("_id", "site_id")}
        body["key"] = SETTING_KEY
        # Creates the setting the first time, updates it after
        client.classic("POST", f"set/setting/{SETTING_KEY}", body)
        return
    client.v2("PUT", NETWORKS_ENDPOINT, change.body)
