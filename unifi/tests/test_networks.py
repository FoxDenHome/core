import unittest

from unifisync import networks, sync

from tests import plans
from tests.fakes import FakeClient


def fake_with_zone() -> FakeClient:
    client = FakeClient()
    client.add(
        "firewall/zone",
        {"_id": "zone-internal", "name": "Internal", "zone_key": "internal"},
    )
    return client


class TestHelpers(unittest.TestCase):
    def test_parse_duration(self) -> None:
        self.assertEqual(networks.parse_duration("1h"), 3600)
        self.assertEqual(networks.parse_duration("1d"), 86400)
        self.assertEqual(networks.parse_duration("1h30m"), 5400)
        self.assertEqual(networks.parse_duration("90"), 90)
        with self.assertRaises(ValueError):
            networks.parse_duration("1x")

    def test_router_addresses(self) -> None:
        addresses = networks.router_addresses(plans.plan())
        self.assertIn("10.2.1.1", addresses)
        self.assertIn("fd2c:f4cb:63be:2::102", addresses)
        self.assertIn("10.99.1.1", addresses)
        self.assertNotIn("10.2.0.1", addresses)

    def test_gateway_without_vip_is_primary_router(self) -> None:
        vlan = plans.vlan("cghmn", 9, ipv6=False, vip=False)
        self.assertEqual(networks.gateway(vlan, "ipv4"), "10.9.1.1")


class TestDesired(unittest.TestCase):
    def setUp(self) -> None:
        self.wanted = networks.desired(plans.plan(), "zone")

    def test_gateway_network(self) -> None:
        lan = self.wanted["2"]
        self.assertEqual(lan["purpose"], "corporate")
        self.assertEqual((lan["vlan_enabled"], lan["vlan"]), (True, 2))
        self.assertEqual(lan["firewall_zone_id"], "zone")
        self.assertEqual(lan["ip_subnet"], "10.2.0.1/16")
        # Both routers' pools, one range
        self.assertEqual(
            (lan["dhcpd_start"], lan["dhcpd_stop"]), ("10.2.100.0", "10.2.199.255")
        )
        self.assertEqual(lan["dhcpd_leasetime"], 3600)
        self.assertEqual(lan["domain_name"], "foxden.network")
        # The routers' own addresses become the gateway, the rest emptied
        self.assertEqual(
            [lan[f"dhcpd_dns_{i}"] for i in range(1, 5)], ["10.2.0.1", "", "", ""]
        )
        self.assertTrue(lan["dhcpd_ntp_enabled"])
        self.assertEqual((lan["dhcpd_ntp_1"], lan["dhcpd_ntp_2"]), ("10.2.0.1", ""))

    def test_netboot(self) -> None:
        self.assertIs(self.wanted["2"]["dhcpd_boot_enabled"], False)
        plan = plans.plan()
        lan = next(v for v in plan["vlans"] if v["vlanId"] == 2)
        lan["netboot"] = {"server": "10.2.2.5", "filename": "ipxe.efi"}
        wanted = networks.desired(plan, "zone")
        self.assertEqual(
            {k: v for k, v in wanted["2"].items() if k.startswith("dhcpd_boot")},
            {
                "dhcpd_boot_enabled": True,
                "dhcpd_boot_server": "10.2.2.5",
                "dhcpd_boot_filename": "ipxe.efi",
            },
        )
        # Only there
        self.assertIs(wanted["51"]["dhcpd_boot_enabled"], False)

    def test_untagged(self) -> None:
        mgmt = self.wanted["1"]
        self.assertFalse(mgmt["vlan_enabled"])
        self.assertNotIn("vlan", mgmt)

    def test_ipv6(self) -> None:
        lan = self.wanted["2"]
        self.assertEqual(lan["ipv6_interface_type"], "static")
        self.assertEqual(lan["ipv6_subnet"], "fd2c:f4cb:63be:2::1/64")
        self.assertEqual(lan["ipv6_client_address_assignment"], "slaac")
        self.assertFalse(lan["dhcpdv6_dns_auto"])
        self.assertEqual(lan["dhcpdv6_dns_1"], "fd2c:f4cb:63be:2::1")
        self.assertEqual(lan["dhcpdv6_dns_2"], "")

    def test_ipv4_only(self) -> None:
        self.assertNotIn("ipv6_interface_type", self.wanted["51"])


class TestPlan(unittest.TestCase):
    def test_adopts_default_network_and_prunes_strays(self) -> None:
        client = fake_with_zone()
        client.add(
            networks.RESOURCE,
            {
                "name": "Default",
                "purpose": "corporate",
                "vlan_enabled": False,
                "attr_no_delete": True,
                "mdns_enabled": True,
            },
        )
        client.add(
            networks.RESOURCE,
            {"name": "old", "purpose": "corporate", "vlan_enabled": True, "vlan": 99},
        )
        # Not a LAN: vpn.py's, never touched here
        client.add(networks.RESOURCE, {"name": "wg-vpn", "purpose": "remote-user-vpn"})
        client.add(networks.RESOURCE, {"name": "wan", "purpose": "wan"})
        result = networks.plan(client, plans.plan())
        actions = sorted((c.action, c.key) for c in result.changes)
        self.assertEqual(
            actions,
            [
                (sync.CREATE, "vlan 2 (lan)"),
                (sync.CREATE, "vlan 51 (retro)"),
                (sync.DELETE, "vlan 99 (old)"),
                (sync.UPDATE, "vlan 1 (mgmt)"),
            ],
        )
        for change in result.changes:
            networks.apply(client, change)
        rows = client.rows(networks.RESOURCE)
        default = next(n for n in rows if n.get("attr_no_delete"))
        self.assertEqual(default["name"], "mgmt")
        # Settings nix doesn't manage stay
        self.assertTrue(default["mdns_enabled"])
        self.assertIn("wg-vpn", {n["name"] for n in rows})
        self.assertEqual(networks.plan(client, plans.plan()).changes, [])


if __name__ == "__main__":
    unittest.main()
