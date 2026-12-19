"""The console's dynamic DNS: one ClouDNS DynamicURL per dynamic A record of
the public zones (dynDns in nix, flake output dns.json), so the DDNS keeps
them at the WAN address.

Classic API (rest/dynamicdns), service "custom": the console calls
https://<server> whenever its WAN address changes, and ClouDNS sets the
record to the address the request comes from (ipv4. so it's always the
IPv4 one). The DynamicURL keys come from `dns/dns.py dynamic-keys`, which
needs ClouDNS credentials: UNIFI_DDNS_KEYS names a file holding its output,
or else it's run here with CLOUDNS_AUTH_ID/CLOUDNS_PASSWORD. Without either,
the section is left alone.

Every dynamic DNS entry nix doesn't want is deleted, so one set up by hand
goes away once its record is managed here.
"""

import json
import os
import subprocess
from pathlib import Path
from typing import Any

from . import sync
from .api import Console

KIND = "dynamic dns"
RESOURCE = "rest/dynamicdns"
INTERFACE = "wan"
# The console appends the host name to the URL: &host= makes it a parameter
# ClouDNS ignores
SERVER = "ipv4.cloudns.net/api/dynamicURL/?q={key}&host="
# Unused by ClouDNS, but the console wants a login
LOGIN = "foxden"
# Write-only on some firmware: only compared when the console returns it
SECRET = "x_password"

DNS_PY = Path(__file__).resolve().parent.parent.parent / "dns" / "dns.py"


def load_keys() -> dict[str, str] | None:
    """fqdn => DynamicURL key, None when there's no way to get them"""
    path = os.environ.get("UNIFI_DDNS_KEYS")
    if path:
        keys: dict[str, str] = json.loads(Path(path).read_text())
        return keys
    if not os.environ.get("CLOUDNS_AUTH_ID"):
        return None
    out = subprocess.check_output(
        [str(DNS_PY), "dynamic-keys"], cwd=DNS_PY.parent, text=True
    )
    dynamic: dict[str, str] = json.loads(out)
    return dynamic


def desired(keys: dict[str, str]) -> dict[str, dict[str, Any]]:
    return {
        fqdn: {
            "service": "custom",
            "interface": INTERFACE,
            "host_name": fqdn,
            "login": LOGIN,
            SECRET: key,
            "server": SERVER.format(key=key),
        }
        for fqdn, key in keys.items()
    }


def plan(client: Console, keys: dict[str, str] | None) -> sync.Plan:
    p = sync.Plan()
    if not keys:
        p.warnings.append(
            "no DynamicURL keys (UNIFI_DDNS_KEYS or ClouDNS credentials): "
            "dynamic DNS is left alone"
        )
        return p
    wanted = desired(keys)
    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for entry in client.classic("GET", RESOURCE):
        k = entry.get("host_name") or entry["_id"]
        if k in live:
            k = f"{k} [{entry['_id']}]"
        live[k] = (entry["_id"], entry)
        if k in wanted and SECRET not in entry:
            # Can't tell, so don't rewrite it every run (the key is in server)
            wanted[k] = {f: v for f, v in wanted[k].items() if f != SECRET}
    p.changes = sync.reconcile(KIND, wanted, live, set(live))
    # Updates must carry the secret even where it isn't compared
    for change in p.changes:
        if change.action == sync.UPDATE and change.body is not None:
            change.body[SECRET] = keys[change.key]
    return p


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
