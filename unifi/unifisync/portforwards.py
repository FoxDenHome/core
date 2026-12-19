"""Port forwards from the port-forward dnat rules in nix (flake output
firewall.json.router, table nat).

Classic API (rest/portforward). A TCP and a UDP rule for the same port and
target become one tcp_udp forward. UniFi allows the forwarded traffic and
loops it back for LAN clients itself, so the MikroTik's hairpin rules have no
counterpart. Every port forward nix doesn't declare is deleted.
"""

from typing import Any

from . import sync
from .api import Console

KIND = "port forward"
RESOURCE = "rest/portforward"
NAME_MAX = 64


def _target(rule: dict[str, Any]) -> tuple[str, str, str, str]:
    """(source, dst_port, fwd, fwd_port)"""
    dst_port = str(rule["dstport"])
    to_ports = rule.get("toPorts")
    fwd_port = str(to_ports) if to_ports not in (None, "") else dst_port
    return rule.get("source") or "any", dst_port, rule["toAddresses"], fwd_port


def key(forward: dict[str, Any]) -> str:
    return (
        f"{forward.get('proto')} {forward.get('src', 'any')}:{forward.get('dst_port')}"
        f" -> {forward.get('fwd')}:{forward.get('fwd_port')}"
    )


def desired(
    raw_rules: list[dict[str, Any]],
) -> tuple[dict[str, dict[str, Any]], list[str]]:
    protos: dict[tuple[str, str, str, str], set[str]] = {}
    names: dict[tuple[str, str, str, str], str] = {}
    warnings: list[str] = []
    for rule in raw_rules:
        if rule.get("table") != "nat":
            continue
        label = rule.get("comment") or str(rule)
        if rule.get("chain") != "port-forward" or rule.get("action") != "dnat":
            warnings.append(f"skipped {label}: only port-forward dnat rules map")
            continue
        if rule.get("protocol") not in ("tcp", "udp") or not rule.get("dstport"):
            warnings.append(f"skipped {label}: needs a TCP/UDP destination port")
            continue
        target = _target(rule)
        protos.setdefault(target, set()).add(rule["protocol"])
        names.setdefault(target, rule.get("comment") or f"nix {target[2]}")

    out: dict[str, dict[str, Any]] = {}
    for target, proto_set in protos.items():
        src, dst_port, fwd, fwd_port = target
        proto = "tcp_udp" if proto_set == {"tcp", "udp"} else proto_set.pop()
        forward = {
            "name": names[target][:NAME_MAX],
            "enabled": True,
            "pfwd_interface": "wan",
            "src": src,
            "dst_port": dst_port,
            "fwd": fwd,
            "fwd_port": fwd_port,
            "proto": proto,
            "log": False,
        }
        out[key(forward)] = forward
    return out, warnings


def plan(client: Console, raw_rules: list[dict[str, Any]]) -> sync.Plan:
    wanted, warnings = desired(raw_rules)
    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for forward in client.classic("GET", RESOURCE):
        k = key(forward)
        if k in live:
            k = f"{k} [{forward['_id']}]"
        live[k] = (forward["_id"], forward)
    return sync.Plan(sync.reconcile(KIND, wanted, live, set(live)), warnings)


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
