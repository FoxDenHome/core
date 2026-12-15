#!/usr/bin/env python3
"""Makes the UniFi gateway match nix, the way mikrotik/configure.py did for
the MikroTik routers.

  networks      VLANs, gateway addresses, DHCP scopes, IPv6 (routers.json)
  mdns          the mDNS reflector, on the VLANs with mdns (routers.json)
  vpn           WireGuard: wg-vpn, wg-s2s and its peers, wg-cghmn and its route
  reservations  DHCP reservations, named after nix (dhcp.json.router)
  dns           local DNS records and forwarders (dns.json, internal)
  contentfilter DNS block lists and ad blocking (content filtering) per network
  portforwards  port forwards (firewall.json.router, nat)
  firewall      firewall policies from the VLANs (firewall.json.router), and
                the blocked networks (Anubis' crawler lists) as network lists
  ddns          the console's dynamic DNS: a ClouDNS DynamicURL per dynamic A
                record (dns.json, dynDns)
  snmp          SNMP on every device: the site's v1/v2c community (the
                dashboard's), and each device's contact and location
  ntp           the console's own NTP client: tinytime by address, then
                pool.ntp.org
  apps          foxIngress, foxMail and the rack dashboard on the console
                itself, over SSH (udmApps, nix/modules/lib/udm.nix)

Stateless: it reads what's live each run, adds what's missing, fixes what
differs and deletes what nix doesn't know (user-defined entities only, never
the console's own).

  ./unifi.py [plan] [--only S]          show what apply would change
  ./unifi.py apply [--only S] [--yes]   change it

Needs UNIFI_HOST (the console, host[:port]), UNIFI_USERNAME/UNIFI_PASSWORD
(a local admin, never a UI.com account: this has to work without internet),
optionally UNIFI_CERT_SHA256 to pin its certificate, unifi/secrets/wireguard.yaml
(sops) to create the WireGuard tunnels, unifi/secrets/dashboard.yaml for the
SNMP community, for ddns UNIFI_DDNS_KEYS (a file holding the output of
`dns/dns.py dynamic-keys`) or the ClouDNS credentials to run it, and
optionally UNIFI_SITE (default:
default). apps needs SSH as root to the console (UNIFI_SSH, default
root@<UNIFI_HOST>) and the sops files of unifi/secrets/ the apps name.
"""

import argparse
import sys
from collections.abc import Callable
from typing import Any

from unifisync import (
    apps,
    blocklists,
    clients,
    contentfilter,
    ddns,
    dns,
    firewall,
    mdns,
    networks,
    nix,
    ntp,
    portforwards,
    snmp,
    sync,
    vpn,
)
from unifisync.api import Client

SECTIONS = [
    "networks",
    "mdns",
    "vpn",
    "reservations",
    "dns",
    "contentfilter",
    "portforwards",
    "firewall",
    "ddns",
    "snmp",
    "ntp",
    "apps",
]


class Inputs:
    """The flake outputs, built once"""

    def __init__(self) -> None:
        self._cache: dict[str, Any] = {}

    def get(self, output: str) -> Any:
        if output not in self._cache:
            self._cache[output] = nix.load_json(output)
        return self._cache[output]


def plan_section(
    client: Client, inputs: Inputs, section: str
) -> tuple[sync.Plan, Callable[[sync.Change], str | None]]:
    """The section's plan, and how to apply one of its changes (returning a
    warning instead of failing where that's how the section handles it)"""
    if section == "networks":
        p = networks.plan(client, inputs.get("routers.json"))
        return p, lambda c: networks.apply(client, c)
    if section == "mdns":
        p = mdns.plan(client, inputs.get("routers.json"))
        return p, lambda c: mdns.apply(client, c)
    if section == "vpn":
        p, vpn_context = vpn.plan(client, inputs.get("routers.json"))
        p.changes.sort(key=vpn.sort_key)
        return p, lambda c: vpn.apply(client, c, vpn_context)
    if section == "reservations":
        p = clients.plan(client, inputs.get("dhcp.json.router"))
        p.changes.sort(key=clients.sort_key)
        return p, lambda c: clients.apply(client, c)
    if section == "dns":
        p = dns.plan(client, inputs.get("dns.json"))
        return p, lambda c: dns.apply(client, c)
    if section == "contentfilter":
        p = contentfilter.plan(client, inputs.get("routers.json"))
        return p, lambda c: contentfilter.apply(client, c)
    if section == "portforwards":
        p = portforwards.plan(client, inputs.get("firewall.json.router"))
        return p, lambda c: portforwards.apply(client, c)
    if section == "ddns":
        p = ddns.plan(client, ddns.load_keys())
        return p, lambda c: ddns.apply(client, c)
    if section == "snmp":
        p = snmp.plan(client, snmp.load_community())
        return p, lambda c: snmp.apply(client, c)
    if section == "ntp":
        p = ntp.plan(client)
        return p, lambda c: ntp.apply(client, c)
    if section == "apps":
        p, apps_context = apps.plan()
        p.changes.sort(key=apps.sort_key)
        return p, lambda c: apps.apply(c, apps_context)
    p, context = firewall.plan(
        client,
        inputs.get("firewall.json.router"),
        inputs.get("routers.json"),
        blocklists.load(),
    )
    p.changes.sort(key=firewall.sort_key)
    return p, lambda c: firewall.apply(client, c, context)


def show(section: str, p: sync.Plan) -> None:
    print(f"== {section}")
    for warning in p.warnings:
        print(f"! {warning}")
    for change in p.changes:
        print(change.describe())
    counts = ", ".join(f"{p.count(k)} {k}" for k in sync.ORDER)
    print(f"Plan: {counts}")


def cmd(args: argparse.Namespace, apply: bool) -> int:
    client = Client.from_env()
    inputs = Inputs()
    sections = [args.only] if args.only else SECTIONS

    plans = {s: plan_section(client, inputs, s)[0] for s in sections}
    for section in sections:
        show(section, plans[section])
    deletes = sum(p.count(sync.DELETE) for p in plans.values())
    pending = sum(len(p.changes) for p in plans.values())

    if not apply or not pending:
        return 0
    if deletes > args.max_deletes:
        print(
            f"Refusing to delete {deletes} entities (--max-deletes {args.max_deletes})"
        )
        return 1
    if not args.yes and input("Apply? [y/N] ").strip().lower() != "y":
        print("Aborted")
        return 1

    # Re-planned right before applying: a section can depend on what an
    # earlier one created (reservations and policies on new networks)
    deleted = 0
    for section in sections:
        p, apply_change = plan_section(client, inputs, section)
        if not p.changes:
            continue
        deleted += p.count(sync.DELETE)
        if deleted > args.max_deletes:
            print(
                f"Refusing to delete {deleted} entities (--max-deletes {args.max_deletes})"
            )
            return 1
        print(f"== {section}")
        for change in p.changes:
            print(change.describe())
            warning = apply_change(change)
            if warning:
                print(f"! {warning}")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="Makes the UniFi gateway match nix")
    sub = parser.add_subparsers(dest="cmd")
    p_plan = sub.add_parser("plan", help="show what apply would change")
    p_apply = sub.add_parser("apply", help="make it match nix")
    for p in (p_plan, p_apply):
        p.add_argument("--only", choices=SECTIONS, help="only this (default: all)")
    p_apply.add_argument("--yes", action="store_true", help="don't ask")
    p_apply.add_argument(
        "--max-deletes",
        type=int,
        default=20,
        help="refuse to apply if it deletes more entities (default: %(default)s)",
    )
    args = parser.parse_args()
    args.only = getattr(args, "only", None)
    return cmd(args, apply=args.cmd == "apply")


if __name__ == "__main__":
    sys.exit(main())
