import copy
import unittest
from typing import Any

from configure.basics import (
    MTikBasics,
    MTikTable,
    make_internal_basics,
    refresh_basics_router,
)
from configure.util import MTikRouter
from tests.fakes import FakeResource, FakeRouter, quiet

ADDRESSES = "/ip/address"


def run(basics: MTikBasics, resources: dict[str, FakeResource]) -> None:
    quiet(refresh_basics_router, basics, FakeRouter(resources))


def mtik_router(name: str) -> MTikRouter:
    return MTikRouter(
        host=f"{name}.foxden.network",
        vrrp_priority_online=50,
        vrrp_priority_offline=10,
    )


def plan_router(index: int) -> dict[str, Any]:
    return {
        "index": index,
        "addresses": [
            {"interface": "wg-s2s", "address": f"10.99.1.{index}/16", "local": True},
            {"interface": "wg-s2s", "address": "10.99.0.1/32", "local": True},
            {"interface": "vlan-lan", "address": f"10.2.6.{index}/24", "local": False},
        ],
    }


def plan_vlan_routers(vlan: int, ipv6: bool) -> dict[str, Any]:
    return {
        name: {
            "ipv4": f"10.{vlan}.1.{index}/16",
            "ipv6": f"fd2c:f4cb:63be:{vlan}::10{index}/64" if ipv6 else None,
            "pool": f"10.{vlan}.{50 + 50 * index}.0-10.{vlan}.{99 + 50 * index}.255",
        }
        for name, index in (("router", 1), ("router-backup", 2))
    }


PLAN: dict[str, Any] = {
    "routers": {"router": plan_router(1), "router-backup": plan_router(2)},
    "vlans": [
        {
            "name": "mgmt",
            "vlanId": 1,
            "mtu": 9000,
            "native": True,
            "leaseTime": "1h",
            "interfaceList": "iface-mgmt",
            "ipv4": {
                "network": "10.1.0.0/16",
                "gateway": "10.1.0.1",
                "dns": ["10.1.0.1", "10.1.1.1", "10.1.1.2"],
                "ntp": ["10.1.1.1", "10.1.1.2"],
                "domain": "foxden.network",
            },
            "ipv6": {
                "network": "fd2c:f4cb:63be:1::/64",
                "dns": [
                    "fd2c:f4cb:63be:1::1",
                    "fd2c:f4cb:63be:1::101",
                    "fd2c:f4cb:63be:1::102",
                ],
                "ntp": ["fd2c:f4cb:63be:1::101", "fd2c:f4cb:63be:1::102"],
            },
            "vips": [
                {
                    "name": "gateway",
                    "vrid": 1,
                    "ipv4": "10.1.0.1",
                    "vrid6": 2,
                    "ipv6": "fd2c:f4cb:63be:1::1",
                }
            ],
            "routers": plan_vlan_routers(1, True),
        },
        {
            "name": "retro",
            "vlanId": 7,
            "mtu": 1500,
            "native": False,
            "leaseTime": "1h",
            "interfaceList": "iface-retro",
            "ipv4": {
                "network": "10.7.0.0/16",
                "gateway": "10.7.0.1",
                "dns": ["10.7.0.1", "10.7.1.1", "10.7.1.2"],
                "ntp": ["10.7.1.1", "10.7.1.2"],
                "domain": "foxden.network",
            },
            "ipv6": None,
            "vips": [{"name": "gateway", "vrid": 1, "ipv4": "10.7.0.1"}],
            "routers": plan_vlan_routers(7, False),
        },
    ],
}


def rows(basics: MTikBasics, path: str) -> list[dict[str, str]]:
    return [
        row
        for item in basics.config
        if isinstance(item, MTikTable) and item.path == path
        for row in item.rows
    ]


class TestRefreshBasicsRouter(unittest.TestCase):
    def test_adds_updates_and_prunes(self) -> None:
        basics = MTikBasics()
        basics.table(
            ADDRESSES,
            ("address", "interface"),
            [
                {"address": "10.1.1.1/16", "interface": "vlan-mgmt", "comment": "new"},
                {"address": "10.2.1.1/16", "interface": "vlan-lan"},
            ],
            prune=lambda row: not row["interface"].startswith("veth-"),
        )
        res = FakeResource(
            [
                {"address": "10.1.1.1/16", "interface": "vlan-mgmt", "comment": "old"},
                {"address": "10.9.1.1/16", "interface": "vlan-gone"},
                {"address": "172.17.0.1/24", "interface": "veth-foxingress"},
                {"address": "10.5.5.5/16", "interface": "wan", "dynamic": "true"},
            ]
        )
        run(basics, {ADDRESSES: res})
        self.assertEqual(
            res.attribs(),
            [
                {"address": "10.1.1.1/16", "interface": "vlan-mgmt", "comment": "new"},
                {"address": "172.17.0.1/24", "interface": "veth-foxingress"},
                {"address": "10.5.5.5/16", "interface": "wan", "dynamic": "true"},
                {"address": "10.2.1.1/16", "interface": "vlan-lan"},
            ],
        )

    def test_noop_when_in_sync(self) -> None:
        basics = MTikBasics()
        basics.table(
            "/interface/list",
            ("name",),
            [{"name": "zone-local", "include": "iface-lan,iface-mgmt"}],
            prune=lambda _: True,
        )
        basics.settings("/system/identity", name="router")
        lists = FakeResource(
            [
                {"name": "all", "builtin": "true"},
                {"name": "zone-local", "include": "iface-mgmt,iface-lan"},
            ]
        )
        identity = FakeResource([{"name": "router"}])
        run(basics, {"/interface/list": lists, "/system/identity": identity})
        self.assertEqual(lists.ops, [])
        self.assertEqual(identity.ops, [])

    def test_create_only_and_can_add(self) -> None:
        basics = MTikBasics()
        basics.table(
            "/interface/vrrp",
            ("name",),
            [{"name": "vrrp-mgmt-dns", "priority": "50", "vrid": "53"}],
            create_only=frozenset({"priority"}),
        )
        basics.table(
            "/interface/ethernet",
            ("default-name",),
            [{"default-name": "ether9", "name": "oob"}],
            can_add=False,
        )
        vrrp = FakeResource([{"name": "vrrp-mgmt-dns", "priority": "10", "vrid": "1"}])
        ethernet = FakeResource([])
        run(basics, {"/interface/vrrp": vrrp, "/interface/ethernet": ethernet})
        self.assertEqual(vrrp.attribs()[0]["priority"], "10")
        self.assertEqual(vrrp.attribs()[0]["vrid"], "53")
        self.assertEqual(ethernet.ops, [])

    def test_split_path_keeps_rows_of_other_tables(self) -> None:
        basics = MTikBasics()
        basics.table(
            "/ipv6/address",
            ("address", "interface"),
            [{"address": "fd2c:f4cb:63be:1::101/64", "interface": "vlan-mgmt"}],
            prune=lambda row: row.get("from-pool", "") == "",
        )
        basics.table(
            "/ipv6/address",
            ("from-pool", "interface"),
            [{"from-pool": "pool-wan", "interface": "vlan-mgmt", "address": "::1"}],
            create_only=frozenset({"address"}),
            prune=lambda row: row.get("from-pool", "") != "",
        )
        res = FakeResource(
            [
                {"address": "fd2c:f4cb:63be:1::101/64", "interface": "vlan-mgmt"},
                {
                    "address": "2001:db8:1::1/64",
                    "from-pool": "pool-wan",
                    "interface": "vlan-mgmt",
                },
                {
                    "address": "2001:db8:2::1/64",
                    "from-pool": "pool-wan",
                    "interface": "lo",
                },
            ]
        )
        run(basics, {"/ipv6/address": res})
        self.assertEqual(res.ops, [("remove", "*3")])


class TestMakeInternalBasics(unittest.TestCase):
    def test_vrrp_group_authority(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router"), "community")
        vrrp = {row["name"]: row for row in rows(basics, "/interface/vrrp")}
        self.assertEqual(vrrp["vrrp-mgmt-gateway"]["group-authority"], "self")
        self.assertEqual(vrrp["vrrp-mgmt-gateway"]["version"], "2")
        self.assertEqual(vrrp["vrrp-mgmt-gateway6"]["v3-protocol"], "ipv6")
        self.assertEqual(vrrp["vrrp-mgmt-gateway6"]["vrid"], "2")

    def test_vlans_on_bridge(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router"), "community")
        vlan_ifaces = {row["name"]: row for row in rows(basics, "/interface/vlan")}
        self.assertEqual(vlan_ifaces["vlan-mgmt"]["vlan-id"], "1")
        self.assertTrue(
            all(row["interface"] == "bridge" for row in vlan_ifaces.values())
        )
        (port,) = rows(basics, "/interface/bridge/port")
        self.assertEqual((port["interface"], port["pvid"]), ("trunk", "1"))
        bridge_vlans = {
            row["vlan-ids"]: row for row in rows(basics, "/interface/bridge/vlan")
        }
        self.assertEqual(
            (bridge_vlans["1"]["tagged"], bridge_vlans["1"]["untagged"]),
            ("bridge", "trunk"),
        )
        self.assertEqual(
            (bridge_vlans["7"]["tagged"], bridge_vlans["7"]["untagged"]),
            ("bridge,trunk", ""),
        )

    def test_blocked_address_lists(self) -> None:
        blocked = {"blocked-test": ["192.0.2.0/24", "198.51.100.7/32", "2001:db8::/32"]}
        basics = make_internal_basics(PLAN, mtik_router("router"), "community", blocked)
        v4 = [
            row["address"]
            for row in rows(basics, "/ip/firewall/address-list")
            if row["list"] == "blocked-test"
        ]
        v6 = [
            row["address"]
            for row in rows(basics, "/ipv6/firewall/address-list")
            if row["list"] == "blocked-test"
        ]
        self.assertEqual(v4, ["192.0.2.0/24", "198.51.100.7"])
        self.assertEqual(v6, ["2001:db8::/32"])

    def test_backup_serves_its_pools(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router-backup"), "community")
        servers = {row["name"]: row for row in rows(basics, "/ip/dhcp-server")}
        self.assertEqual(servers["dhcp-mgmt"]["address-pool"], "pool-mgmt")
        self.assertEqual(servers["dhcp-retro"]["address-pool"], "pool-retro")
        self.assertEqual(servers["dhcp-mgmt"]["authoritative"], "after-10sec-delay")
        pools = [row["name"] for row in rows(basics, "/ip/pool")]
        self.assertEqual(pools, ["pool-mgmt", "pool-retro", "pool-oob"])

    def test_static_only_without_pool(self) -> None:
        plan = copy.deepcopy(PLAN)
        plan["vlans"][1]["routers"]["router-backup"]["pool"] = None
        basics = make_internal_basics(plan, mtik_router("router-backup"), "community")
        servers = {row["name"]: row for row in rows(basics, "/ip/dhcp-server")}
        self.assertEqual(servers["dhcp-retro"]["address-pool"], "static-only")

    def test_stateless_dhcpv6(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router"), "community")
        [nd] = [row for row in rows(basics, "/ipv6/nd") if "interface" in row]
        self.assertEqual(nd["managed-address-configuration"], "false")
        self.assertEqual(nd["other-configuration"], "true")
        options = {row["name"]: row for row in rows(basics, "/ipv6/dhcp-server/option")}
        self.assertEqual(options["dns-mgmt"]["code"], "23")
        self.assertEqual(
            options["dns-mgmt"]["value"],
            "0xfd2cf4cb63be00010000000000000001"
            "fd2cf4cb63be00010000000000000101"
            "fd2cf4cb63be00010000000000000102",
        )
        self.assertEqual(options["ntp-mgmt"]["code"], "56")
        self.assertEqual(
            options["ntp-mgmt"]["value"],
            "0x00010010fd2cf4cb63be00010000000000000101"
            "00010010fd2cf4cb63be00010000000000000102",
        )
        [server] = rows(basics, "/ipv6/dhcp-server")
        self.assertEqual(server["interface"], "vlan-mgmt")
        self.assertEqual(server["address-pool"], "static-only")
        self.assertEqual(server["prefix-pool"], "static-only")
        self.assertEqual(server["dhcp-option"], "dns-mgmt,ntp-mgmt")

    def test_no_public_ipv6(self) -> None:
        for name in ("router", "router-backup"):
            basics = make_internal_basics(PLAN, mtik_router(name), "community")
            addresses = rows(basics, "/ipv6/address")
            self.assertTrue(addresses)
            for row in addresses:
                self.assertTrue(row["address"].startswith("fd2c:"), row)
            self.assertEqual(rows(basics, "/ipv6/pool"), [])
            self.assertEqual(rows(basics, "/ipv6/dhcp-client"), [])
            self.assertEqual(rows(basics, "/interface/6to4"), [])
            self.assertEqual(
                [row["dst-address"] for row in rows(basics, "/ipv6/route")],
                ["fd2c:f4cb:63be::/60"],
            )

    def test_local_ip_list(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router"), "community")
        local = {row["address"] for row in rows(basics, "/ip/firewall/address-list")}
        self.assertEqual(
            local,
            {"10.1.1.1", "10.1.0.1", "10.7.1.1", "10.7.0.1", "10.99.1.1", "10.99.0.1"},
        )

    def test_blackhole_routes_in_sync_without_flag(self) -> None:
        # The API reads blackhole back as an empty flag
        full = make_internal_basics(PLAN, mtik_router("router"), "community")
        basics = MTikBasics(
            config=[item for item in full.config if item.path == "/ip/route"]
        )
        res = FakeResource(
            [
                {k: v for k, v in row.items() if k != "blackhole"}
                for row in rows(full, "/ip/route")
            ]
        )
        run(basics, {"/ip/route": res})
        self.assertEqual(res.ops, [])

    def test_added_rows_survive_later_tables_of_path(self) -> None:
        # /ipv6/address is split over a static and a from-pool table
        basics = MTikBasics(
            config=[
                MTikTable(
                    path=ADDRESSES,
                    key=("address",),
                    rows=[{"address": "10.0.0.1/32"}],
                    prune=lambda _: True,
                ),
                MTikTable(path=ADDRESSES, key=("from-pool",), rows=[]),
            ]
        )
        res = FakeResource([])
        run(basics, {ADDRESSES: res})
        self.assertEqual([row["address"] for row in res.rows], ["10.0.0.1/32"])

    def test_dhcp_network_flags_in_sync_without_false(self) -> None:
        # The API only reads ntp-none back when it's set
        full = make_internal_basics(PLAN, mtik_router("router"), "community")
        path = "/ip/dhcp-server/network"
        basics = MTikBasics(config=[item for item in full.config if item.path == path])
        res = FakeResource(
            [{k: v for k, v in row.items() if v != "false"} for row in rows(full, path)]
        )
        run(basics, {path: res})
        self.assertEqual(res.ops, [])

    def test_bgp_leftovers_pruned(self) -> None:
        basics = make_internal_basics(PLAN, mtik_router("router"), "community")
        paths = [
            "/routing/filter/rule",
            "/routing/bgp/instance",
            "/routing/bgp/connection",
        ]
        for path in paths:
            [table] = [
                item
                for item in basics.config
                if isinstance(item, MTikTable) and item.path == path
            ]
            self.assertEqual(table.rows, [])
            self.assertIsNotNone(table.prune)
        # Pruned backwards: connections before the instance and filters
        order = [
            item.path
            for item in basics.config
            if isinstance(item, MTikTable) and item.path in paths
        ]
        self.assertEqual(order, paths)


if __name__ == "__main__":
    unittest.main()
