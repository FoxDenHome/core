"""The console's own NTP client (the gateway's "Network Time Protocol (NTP)"
panel, Advanced, in the device settings): the site setting ntp
(set/setting/ntp), Auto off and SERVERS in its four slots.

systemd-timesyncd on the console keeps its clock from these, and foxden-ntpd
(apps, nix/modules/lib/udm.nix) hands that clock out to the VLANs. The UI
only takes IPv4 addresses and hostnames, no IPv6. tinytime goes by address, not
its hostname: the console's clock must not wait on DNS.
"""

from typing import Any

from . import sync
from .api import Console

KIND = "ntp setting"
KEY = "ntp"
SLOTS = 4

# tinytime first, as foxden-ntpd's upstreams in nix/modules/lib/udm.nix
SERVERS = ["10.1.0.123", "pool.ntp.org"]


def desired() -> dict[str, Any]:
    slots = SERVERS + [""] * (SLOTS - len(SERVERS))
    return {
        "setting_preference": "manual",
        **{f"ntp_server_{i + 1}": server for i, server in enumerate(slots)},
    }


def plan(client: Console) -> sync.Plan:
    p = sync.Plan()
    wanted = desired()
    live = next(
        (s for s in client.classic("GET", "get/setting") if s.get("key") == KEY),
        None,
    )
    if live is None:
        p.changes.append(sync.Change(KIND, sync.CREATE, KEY, wanted))
        return p
    # An empty slot may come back missing or null
    current = dict(live)
    for k in wanted:
        if k.startswith("ntp_server_"):
            current[k] = (live.get(k) or "").strip()
    diff = sync.differences(wanted, current)
    if diff:
        p.changes.append(
            sync.Change(
                KIND, sync.UPDATE, KEY, sync.merge(live, wanted), live.get("_id"), diff
            )
        )
    return p


def apply(client: Console, change: sync.Change) -> None:
    assert change.body is not None
    body = {k: v for k, v in change.body.items() if k not in ("_id", "site_id")}
    body["key"] = KEY
    # Creates the setting the first time, updates it after
    client.classic("POST", f"set/setting/{KEY}", body)
