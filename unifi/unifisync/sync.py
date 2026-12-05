"""Diffing desired entities against live ones, shared by every resource"""

import json
from dataclasses import dataclass, field
from typing import Any

CREATE = "create"
UPDATE = "update"
DELETE = "delete"
ORDER = (CREATE, UPDATE, DELETE)

# Discriminators: a subtree whose kind changed is replaced, not merged
DISCRIMINATORS = ("type", "purpose", "matching_target", "port_matching_type")
# Never sent back on updates
READ_ONLY = frozenset({"_id", "index"})


@dataclass
class Change:
    kind: str
    action: str
    key: str
    body: dict[str, Any] | None = None
    entity_id: str | None = None
    diff: list[str] = field(default_factory=list)

    def describe(self) -> str:
        sign = {CREATE: "+", UPDATE: "~", DELETE: "-"}[self.action]
        line = f"{sign} {self.kind} {self.key}"
        if self.diff:
            line += " (" + ", ".join(self.diff[:6])
            line += ", …)" if len(self.diff) > 6 else ")"
        return line


@dataclass
class Plan:
    changes: list[Change] = field(default_factory=list)
    warnings: list[str] = field(default_factory=list)

    def count(self, action: str) -> int:
        return sum(1 for c in self.changes if c.action == action)

    def extend(self, other: "Plan") -> None:
        self.changes += other.changes
        self.warnings += other.warnings


def _canon(value: Any) -> str:
    return json.dumps(value, sort_keys=True)


def differences(wanted: Any, live: Any, path: str = "") -> list[str]:
    """Paths where live doesn't match wanted. Keys wanted leaves out are not
    compared, list order doesn't matter, and strings compare without case
    (enum values come back in either)."""
    if isinstance(wanted, dict):
        if not isinstance(live, dict):
            return [path or "."]
        out: list[str] = []
        for key, value in wanted.items():
            sub = f"{path}.{key}" if path else key
            out += differences(value, live.get(key), sub)
        return out
    if isinstance(wanted, list):
        if not isinstance(live, list) or len(wanted) != len(live):
            return [path or "."]
        remaining = list(live)
        for item in wanted:
            match = next((x for x in remaining if not differences(item, x)), None)
            if match is None:
                return [path or "."]
            remaining.remove(match)
        return []
    if isinstance(wanted, str) and isinstance(live, str):
        return [] if wanted.lower() == live.lower() else [path or "."]
    if isinstance(wanted, bool) or isinstance(live, bool):
        return [] if wanted is live else [path or "."]
    return [] if wanted == live else [path or "."]


def merge(live: Any, wanted: Any) -> Any:
    """wanted on top of live, keeping live's keys wanted doesn't set (a PUT
    replaces the whole entity)"""
    if not isinstance(live, dict) or not isinstance(wanted, dict):
        return wanted
    for key in DISCRIMINATORS:
        if key in live and key in wanted and _canon(live[key]) != _canon(wanted[key]):
            return wanted
    out = {k: v for k, v in live.items() if k not in READ_ONLY}
    for key, value in wanted.items():
        out[key] = merge(live.get(key), value)
    return out


def reconcile(
    kind: str,
    desired: dict[str, dict[str, Any]],
    live: dict[str, tuple[str, dict[str, Any]]],
    prunable: set[str],
) -> list[Change]:
    """Changes turning live (key => (id, body)) into desired (key => body).
    Only keys in prunable are deleted when nix doesn't want them."""
    changes: list[Change] = []
    for key, body in desired.items():
        if key not in live:
            changes.append(Change(kind, CREATE, key, body))
            continue
        entity_id, current = live[key]
        diff = differences(body, current)
        if diff:
            changes.append(
                Change(kind, UPDATE, key, merge(current, body), entity_id, diff)
            )
    for key in sorted(set(live) - set(desired)):
        if key in prunable:
            entity_id, current = live[key]
            changes.append(Change(kind, DELETE, key, current, entity_id))
    return changes
