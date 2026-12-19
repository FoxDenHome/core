"""Local DNS (v2 static-dns) from the internal horizon of nix (flake output
dns.json), the way mikrotik/configure/dns.py fed the routers' static DNS.

UniFi has A, AAAA, CNAME, MX, TXT and SRV records. Its NS records are
per-domain forwarders (the UI calls them "Forward Domain"), so nix's NS
records are skipped and FORWARDERS below become NS records. No PTR (the
gateway answers those for its DHCP clients itself), no NXDOMAIN (the domains
the routers blackholed are blocked by contentfilter.py instead). Only A and
AAAA records take a wildcard key (*.<name>, which dnsmasq gets as
address=/*.<name>/<ip>, like the console's own *.devices.wifiman.me); the
console refuses it on every other type ("Invalid Hostname"). So wildcard
CNAMEs, like ALIAS records, are flattened to their target's local addresses,
and other wildcards are skipped with a warning (they resolve through public
DNS).

The console answers only the record types it has for a name and forwards the
rest to public DNS. A name with an A but no AAAA here whose public record is a
CNAME gets that CNAME for AAAA, and clients (systemd-resolved, glibc) then
follow it for A too, past the local A. plan() warns about those names: give
them the missing family in nix.

Every static DNS record nix doesn't declare is deleted.
"""

from typing import Any

from . import sync, vpn
from .api import Console

KIND = "dns"
RESOURCE = "static-dns"
# Record types that take a TTL
TTL_TYPES = ("A", "AAAA", "CNAME")

# Family domains, which LAN clients resolve through public DNS like everyone
EXCLUDED_ZONES = {"zoofaeth.de", "candy-girl.net"}
IGNORED_TYPES = {"PTR", "SSHFP", "SOA", "NS"}

# domain => DNS servers
FORWARDERS = {
    "check.getflix.com.au": ["54.187.61.200", "169.55.51.86"],
    "check.getflix.com": ["54.187.61.200", "169.55.51.86"],
    "zattoo.com": ["54.187.61.200", "169.55.51.86"],
    "zahs.tv": ["54.187.61.200", "169.55.51.86"],
    "cghmn": [vpn.CGHMN_DNS],
    "retro": [vpn.CGHMN_DNS],
}


def _strip(name: str) -> str:
    return name.removesuffix(".")


def _fqdn(record: dict[str, Any], zone: str) -> str:
    if record.get("fqdn"):
        return _strip(record["fqdn"])
    return zone if record["name"] == "@" else f"{record['name']}.{zone}"


def _index(
    records: dict[str, list[dict[str, Any]]],
) -> dict[tuple[str, str], list[str]]:
    """(fqdn, A|AAAA) => values, to flatten ALIAS records"""
    out: dict[tuple[str, str], list[str]] = {}
    for zone, zone_records in records.items():
        for record in zone_records:
            if record["type"] in ("A", "AAAA"):
                out.setdefault((_fqdn(record, zone), record["type"]), []).append(
                    record["value"]
                )
    return out


def _record(
    rtype: str, domain: str, value: str, ttl: int, **extra: Any
) -> dict[str, Any]:
    body: dict[str, Any] = {
        "enabled": True,
        "record_type": rtype,
        "key": domain,
        "value": value,
        **extra,
    }
    if rtype in TTL_TYPES:
        body["ttl"] = ttl
    return body


def records_for(
    record: dict[str, Any], zone: str, index: dict[tuple[str, str], list[str]]
) -> list[dict[str, Any]] | str:
    """static-dns bodies for one nix record, or why it has none"""
    rtype = record["type"].upper()
    domain = _fqdn(record, zone)
    wildcard = domain.startswith("*.")
    ttl = int(record.get("ttl") or 3600)
    value = str(record.get("value") or "")
    if rtype in ("A", "AAAA"):
        return [_record(rtype, domain, value, ttl)]
    if rtype == "ALIAS" or (wildcard and rtype == "CNAME"):
        target = _strip(value)
        out = [
            _record(family, domain, v, ttl)
            for family in ("A", "AAAA")
            for v in index.get((target, family), [])
        ]
        if out:
            return out
        if wildcard:
            return f"wildcard {rtype} {domain}: {target} has no local A/AAAA"
        rtype = "CNAME"
    if wildcard:
        return f"wildcard {rtype} {domain} has no UniFi equivalent"
    if rtype == "CNAME":
        return [_record("CNAME", domain, _strip(value), ttl)]
    if rtype == "MX":
        return [
            _record("MX", domain, _strip(value), ttl, priority=int(record["priority"]))
        ]
    if rtype == "TXT":
        return [_record("TXT", domain, value, ttl)]
    if rtype == "SRV":
        labels = domain.split(".")
        if (
            len(labels) < 3
            or not labels[0].startswith("_")
            or not labels[1].startswith("_")
        ):
            return f"SRV {domain} is not _service._proto.<name>"
        return [
            _record(
                "SRV",
                domain,
                _strip(value),
                ttl,
                port=int(record["port"]),
                priority=int(record["priority"]),
                weight=int(record["weight"]),
            )
        ]
    return f"{rtype} {domain} has no UniFi equivalent"


def key(record: dict[str, Any]) -> str:
    """What identifies a record: type, name and value (not TTL or weights)"""
    parts = [
        str(record.get("record_type", "")),
        str(record.get("key", "")).lower(),
        str(record.get("value", "")).lower(),
    ]
    if record.get("record_type") == "SRV":
        parts.append(str(record.get("port")))
    return " ".join(parts)


def desired(dns: dict[str, Any]) -> tuple[dict[str, dict[str, Any]], list[str]]:
    records: dict[str, list[dict[str, Any]]] = dns["records"]["internal"]
    index = _index(records)
    out: dict[str, dict[str, Any]] = {}
    warnings: list[str] = []
    skipped: dict[str, int] = {}
    for zone, zone_records in sorted(records.items()):
        if zone in EXCLUDED_ZONES:
            continue
        for record in zone_records:
            rtype = record["type"].upper()
            if rtype in IGNORED_TYPES:
                skipped[rtype] = skipped.get(rtype, 0) + 1
                continue
            bodies = records_for(record, zone, index)
            if isinstance(bodies, str):
                warnings.append(f"skipped {bodies}")
                continue
            for body in bodies:
                out.setdefault(key(body), body)
    for domain, servers in FORWARDERS.items():
        for server in servers:
            body = {
                "enabled": True,
                "record_type": "NS",
                "key": domain,
                "value": server,
            }
            out[key(body)] = body
    warnings += _family_leaks(dns, out)
    if skipped.get("NS"):
        warnings.append(
            f"skipped {skipped['NS']} NS records (UniFi's NS records are forwarders)"
        )
    return out, warnings


def _family_leaks(dns: dict[str, Any], wanted: dict[str, dict[str, Any]]) -> list[str]:
    """Names served here for one address family whose other family public
    DNS answers (directly or through a CNAME/ALIAS), see the module doc"""
    local: dict[str, set[str]] = {}
    for body in wanted.values():
        local.setdefault(body["key"].lower(), set()).add(body["record_type"])
    public: dict[str, set[str]] = {}
    for zone, zone_records in dns["records"].get("external", {}).items():
        if zone in EXCLUDED_ZONES:
            continue
        for record in zone_records:
            public.setdefault(_fqdn(record, zone).lower(), set()).add(
                record["type"].upper()
            )
    out: list[str] = []
    for name, types in sorted(local.items()):
        if "CNAME" in types or not types & {"A", "AAAA"}:
            continue
        theirs = public.get(name, set())
        for family in ("A", "AAAA"):
            if family not in types and theirs & {family, "CNAME", "ALIAS"}:
                out.append(
                    f"{name} has no local {family}: it resolves through public"
                    f" DNS ({'/'.join(sorted(theirs & {family, 'CNAME', 'ALIAS'}))})"
                )
    return out


def plan(client: Console, dns: dict[str, Any]) -> sync.Plan:
    wanted, warnings = desired(dns)
    live: dict[str, tuple[str, dict[str, Any]]] = {}
    for record in client.v2("GET", RESOURCE) or []:
        k = key(record)
        if k in live:
            k = f"{k} [{record['_id']}]"
        live[k] = (record["_id"], record)
    result = sync.Plan(sync.reconcile(KIND, wanted, live, set(live)), warnings)
    for change in result.changes:
        if change.action == sync.UPDATE:
            # Records are fully described by nix, nothing to keep
            change.body = wanted[change.key]
    return result


def apply(client: Console, change: sync.Change) -> None:
    if change.action == sync.CREATE:
        assert change.body is not None
        client.v2("POST", RESOURCE, change.body)
    elif change.action == sync.UPDATE:
        assert change.body is not None and change.entity_id is not None
        body = {**change.body, "_id": change.entity_id}
        client.v2("PUT", f"{RESOURCE}/{change.entity_id}", body)
    else:
        assert change.entity_id is not None
        client.v2("DELETE", f"{RESOURCE}/{change.entity_id}")
