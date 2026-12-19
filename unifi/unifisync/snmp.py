"""SNMP on every UniFi device, for the rack dashboard (dashboard/, which polls
with SNMP v2c).

Two parts:

  - The site's snmp setting (set/setting/snmp): v1/v2c on, with the
    dashboard's community (SNMP_COMMUNITY in unifi/secrets/dashboard.yaml,
    sops), v3 off. Every device's agent takes its community from here.
  - Each device's snmp_contact and snmp_location (rest/device/<id>). The UI's
    per-device "SNMP" checkbox is no field of its own: it shows as ticked
    whenever one of the two is set, and a device without either runs no
    agent. Every device that has the fields gets CONTACT and LOCATION.
    Offline devices are skipped with a warning: the console takes the
    change without error but drops it.

Nothing is deleted: devices come and go with adoption, not with nix.
"""

import json
import subprocess
from pathlib import Path
from typing import Any

from . import sync
from .api import Console

SETTING_KIND = "snmp setting"
DEVICE_KIND = "device snmp"
SETTING_KEY = "snmp"

# stat/device state of a device the console can't reach
STATE_OFFLINE = 0

CONTACT = "snmp@foxden.network"
LOCATION = "FoxDen"

SECRETS_PATH = Path(__file__).resolve().parent.parent / "secrets" / "dashboard.yaml"


def load_community() -> str | None:
    """The dashboard's SNMP community, None without the sops file"""
    if not SECRETS_PATH.exists():
        return None
    out = subprocess.check_output(
        ["sops", "decrypt", "--output-type", "json", str(SECRETS_PATH)], text=True
    )
    community: str | None = json.loads(out).get("SNMP_COMMUNITY") or None
    return community


def desired_setting(community: str) -> dict[str, Any]:
    return {"enabled": True, "community": community, "enabledV3": False}


def desired_device() -> dict[str, Any]:
    return {"snmp_contact": CONTACT, "snmp_location": LOCATION}


def device_key(device: dict[str, Any]) -> str:
    key: str = device.get("name") or device.get("mac") or device["_id"]
    return key


def plan(client: Console, community: str | None) -> sync.Plan:
    p = sync.Plan()
    if community is None:
        p.warnings.append(
            f"no SNMP_COMMUNITY in {SECRETS_PATH.name}: the site setting is left alone"
        )
    else:
        wanted = desired_setting(community)
        live = next(
            (
                s
                for s in client.classic("GET", "get/setting")
                if s.get("key") == SETTING_KEY
            ),
            None,
        )
        if live is None:
            p.changes.append(
                sync.Change(SETTING_KIND, sync.CREATE, SETTING_KEY, wanted)
            )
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

    wanted_device = desired_device()
    for device in client.classic("GET", "stat/device"):
        if "snmp_contact" not in device and "snmp_location" not in device:
            continue  # no SNMP agent to set
        current = {k: (device.get(k) or "").strip() for k in wanted_device}
        diff = sync.differences(wanted_device, current)
        if diff and device.get("state") == STATE_OFFLINE:
            # The console accepts the PUT but keeps the old values
            p.warnings.append(
                f"skipped {device_key(device)}: offline, retried next run"
            )
            continue
        if diff:
            # Only the two fields: a device PUT takes partial bodies, and the
            # rest of stat/device is mostly read-only state
            p.changes.append(
                sync.Change(
                    DEVICE_KIND,
                    sync.UPDATE,
                    device_key(device),
                    dict(wanted_device),
                    device["_id"],
                    diff,
                )
            )
    p.changes.sort(key=lambda c: (c.kind != SETTING_KIND, c.key))
    return p


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    if change.kind == SETTING_KIND:
        body = {k: v for k, v in change.body.items() if k not in ("_id", "site_id")}
        body["key"] = SETTING_KEY
        # Creates the setting the first time, updates it after
        client.classic("POST", f"set/setting/{SETTING_KEY}", body)
        return
    assert change.entity_id is not None
    client.classic("PUT", f"rest/device/{change.entity_id}", change.body)
