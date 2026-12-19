import unittest
from ipaddress import IPv4Network, ip_address, ip_interface, ip_network
from typing import Any
from unittest import mock

from unifisync import sync, vpn

from tests import plans
from tests.fakes import FakeClient


class PutSpy(FakeClient):
    """Keeps the bodies of the classic API's PUTs"""

    def __init__(self) -> None:
        super().__init__()
        self.sent: list[dict[str, Any]] = []

    def classic(self, method: str, endpoint: str, body: Any = None) -> list[Any]:
        if method == "PUT":
            self.sent.append(body)
        return super().classic(method, endpoint, body)


SECRETS = {
    "WG_VPN_PRIVATE_KEY": "vpn-key",
    "WG_S2S_PRIVATE_KEY": "s2s-key",
    "WG_CGHMN_PRIVATE_KEY": "cghmn-key",
    "WG_CGHMN_PRESHARED_KEY": "cghmn-psk",
}


def run(client: FakeClient, secrets: dict[str, str] | None) -> sync.Plan:
    """Plans and applies the vpn section the way unifi.py does"""
    with mock.patch.object(vpn, "load_secrets", return_value=secrets):
        result, context = vpn.plan(client, plans.plan())
        result.changes.sort(key=vpn.sort_key)
        for change in result.changes:
            vpn.apply(client, change, context)
    return result


class TestDesired(unittest.TestCase):
    def test_tunnels(self) -> None:
        tunnels = vpn.desired_tunnels(plans.plan(), SECRETS)
        # Narrowed from the routers' /16 to the /20 UniFi takes
        self.assertEqual(tunnels["wg-vpn"]["ip_subnet"], "10.100.0.1/20")
        self.assertEqual(tunnels["wg-vpn"]["ipv6_subnet"], "fd2c:f4cb:63be::a64:1/112")
        self.assertEqual(tunnels["wg-vpn"]["local_port"], 13231)
        # Clients get vpn.foxden.network as the endpoint, wg-s2s keeps its own
        self.assertTrue(
            tunnels["wg-vpn"]["vpn_client_configuration_remote_ip_override_enabled"]
        )
        self.assertEqual(
            tunnels["wg-vpn"]["vpn_client_configuration_remote_ip_override"],
            "vpn.foxden.network",
        )
        self.assertNotIn(
            "vpn_client_configuration_remote_ip_override", tunnels["wg-s2s"]
        )
        # Its own address, not the /32 shared next to it
        self.assertEqual(tunnels["wg-s2s"]["ip_subnet"], "10.99.1.1/21")
        self.assertEqual(
            tunnels["wg-s2s"]["ipv6_subnet"], "fd2c:f4cb:63be::a63:101/117"
        )
        self.assertEqual(tunnels["wg-s2s"]["x_wireguard_private_key"], "s2s-key")
        cghmn = tunnels["wg-cghmn"]
        self.assertEqual(cghmn["vpn_type"], "wireguard-client")
        self.assertEqual(cghmn["ip_subnet"], "100.65.0.41/32")
        self.assertEqual(cghmn["wireguard_client_preshared_key"], "cghmn-psk")
        self.assertFalse(cghmn["vpn_client_default_route"])
        self.assertEqual(cghmn["dhcpd_dns_1"], "100.64.12.1")

    def test_no_keys_without_secrets(self) -> None:
        tunnels = vpn.desired_tunnels(plans.plan(), None)
        for body in tunnels.values():
            for field in vpn.SECRET_FIELDS:
                self.assertNotIn(field, body)

    def test_tunnel_networks(self) -> None:
        nets = vpn.tunnel_networks(plans.plan())
        for net in (
            "10.100.0.0/20",
            "fd2c:f4cb:63be::a64:0/112",
            "10.99.0.0/21",
            "fd2c:f4cb:63be::a63:0/117",
            "10.99.12.0/24",
        ):
            self.assertIn(net, nets)

    def test_peers_inside_server_subnet(self) -> None:
        tunnels = vpn.desired_tunnels(plans.plan(), None)
        # UniFi wants a peer's address inside the server's subnet and its
        # allowed IPs outside it
        s2s = ip_interface(tunnels["wg-s2s"]["ip_subnet"]).network
        s2s6 = ip_interface(tunnels["wg-s2s"]["ipv6_subnet"]).network
        for peer in vpn.S2S_PEERS:
            self.assertIn(ip_address(peer.address), s2s)
            self.assertIn(ip_address(peer.address6), s2s6)
            for route in peer.routes:
                self.assertFalse(ip_network(route).overlaps(s2s), route)
                self.assertFalse(ip_network(route).overlaps(s2s6), route)
        # The VPN portal's pool (vpn/cmd/foxden-vpn-portal)
        wg_vpn = ip_interface(tunnels["wg-vpn"]["ip_subnet"]).network
        assert isinstance(wg_vpn, IPv4Network)
        self.assertTrue(IPv4Network("10.100.10.0/24").subnet_of(wg_vpn))

    def test_peers(self) -> None:
        icefox = vpn.desired_peers()["icefox"]
        self.assertEqual(icefox["interface_ip"], "10.99.2.2")
        self.assertIn("10.99.12.0/24", icefox["allowed_ips"])


class TestPlan(unittest.TestCase):
    def test_nothing_created_without_secrets(self) -> None:
        client = FakeClient()
        result = run(client, None)
        self.assertEqual(result.changes, [])
        self.assertEqual(len(result.warnings), 3)

    def test_creates_and_converges(self) -> None:
        client = FakeClient()
        client.classic_store["rest/networkconf"] = [
            {"_id": "lan", "name": "lan", "purpose": "corporate"},
            {"_id": "old", "name": "old-vpn", "vpn_type": "wireguard-server"},
        ]
        client.classic_store["rest/routing"] = [
            {"_id": "r1", "name": "by hand", "type": "static-route"},
        ]
        first = run(client, SECRETS)
        self.assertEqual(
            sorted((c.kind, c.action, c.key) for c in first.changes),
            [
                ("static route", "create", "cghmn"),
                ("static route", "delete", "by hand"),
                ("wireguard", "create", "wg-cghmn"),
                ("wireguard", "create", "wg-s2s"),
                ("wireguard", "create", "wg-vpn"),
                ("wireguard", "delete", "old-vpn"),
                ("wireguard peer", "create", "icefox"),
            ],
        )
        networks = {n["name"]: n for n in client.classic_store["rest/networkconf"]}
        self.assertIn("lan", networks)
        self.assertEqual(networks["wg-vpn"]["x_wireguard_private_key"], "vpn-key")
        (route,) = client.classic_store["rest/routing"]
        self.assertEqual(route["static-route_interface"], networks["wg-cghmn"]["_id"])
        s2s_users = f"wireguard/{networks['wg-s2s']['_id']}/users"
        self.assertEqual(
            {p["name"] for p in client.classic_store[s2s_users]}, {"icefox"}
        )
        self.assertEqual(run(client, SECRETS).changes, [])

    def test_keys_never_resent_and_portal_peers_kept(self) -> None:
        client = PutSpy()
        run(client, SECRETS)
        networks = {n["name"]: n for n in client.classic_store["rest/networkconf"]}
        networks["wg-vpn"]["local_port"] = 1234
        vpn_users = f"wireguard/{networks['wg-vpn']['_id']}/users"
        client.classic_store[vpn_users] = [{"_id": "p", "name": "dori-laptop"}]

        client.sent.clear()
        result = run(client, SECRETS)
        self.assertEqual(
            [(c.action, c.key) for c in result.changes], [("update", "wg-vpn")]
        )
        self.assertNotIn("x_wireguard_private_key", client.sent[0])
        self.assertEqual(
            client.classic_store[vpn_users], [{"_id": "p", "name": "dori-laptop"}]
        )


if __name__ == "__main__":
    unittest.main()
