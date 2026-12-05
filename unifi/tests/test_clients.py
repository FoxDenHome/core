import unittest

from unifisync import clients, sync

from tests.fakes import FakeClient

NETWORKS = [
    {"_id": "net-mgmt", "name": "mgmt", "ip_subnet": "10.1.0.1/16"},
    {"_id": "net-lan", "name": "lan", "ip_subnet": "10.2.0.1/16"},
    {"_id": "net-wol", "name": "wolnet"},
]


class TestDesired(unittest.TestCase):
    def test_network_by_subnet(self) -> None:
        wanted, warnings = clients.desired(
            [
                {
                    "ipv4": "10.2.13.3",
                    "mac": "94:B5:55:2D:82:54",
                    "name": "airgradient",
                },
                {"ipv4": "10.1.10.6", "mac": "AA:00:00:00:00:01", "name": "ap"},
                {"ipv4": "10.99.0.5", "mac": "AA:00:00:00:00:02", "name": "nowhere"},
            ],
            NETWORKS,
        )
        self.assertEqual(
            wanted["94:b5:55:2d:82:54"],
            {
                "mac": "94:b5:55:2d:82:54",
                "name": "airgradient",
                "use_fixedip": True,
                "fixed_ip": "10.2.13.3",
                "network_id": "net-lan",
            },
        )
        self.assertEqual(wanted["aa:00:00:00:00:01"]["network_id"], "net-mgmt")
        self.assertEqual(len(warnings), 1)

    def test_duplicates(self) -> None:
        wanted, warnings = clients.desired(
            [
                {"ipv4": "10.2.0.5", "mac": "AA:00:00:00:00:01", "name": "a"},
                {"ipv4": "10.2.0.6", "mac": "aa:00:00:00:00:01", "name": "b"},
                {"ipv4": "10.2.0.5", "mac": "AA:00:00:00:00:03", "name": "c"},
            ],
            NETWORKS,
        )
        self.assertEqual(list(wanted), ["aa:00:00:00:00:01"])
        self.assertEqual(len(warnings), 2)


class TestPlan(unittest.TestCase):
    def test_converges(self) -> None:
        client = FakeClient()
        client.classic_store["rest/networkconf"] = list(NETWORKS)
        client.classic_store["rest/user"] = [
            # Seen, unnamed: gets reserved
            {"_id": "u1", "mac": "aa:00:00:00:00:01", "oui": "Acme"},
            # Reserved by hand, nix doesn't know it: released
            {
                "_id": "u2",
                "mac": "aa:00:00:00:00:02",
                "name": "stray",
                "use_fixedip": True,
                "fixed_ip": "10.2.0.9",
                "network_id": "net-lan",
                "local_dns_record_enabled": True,
                "local_dns_record": "stray.foxden.network",
            },
            # Merely seen: left alone
            {"_id": "u3", "mac": "aa:00:00:00:00:03"},
        ]
        leases = [
            {"ipv4": "10.2.0.5", "mac": "AA:00:00:00:00:01", "name": "known"},
            {"ipv4": "10.2.0.9", "mac": "AA:00:00:00:00:04", "name": "new"},
        ]
        result = clients.plan(client, leases)  # type: ignore[arg-type]
        result.changes.sort(key=clients.sort_key)
        self.assertEqual(
            [(c.action, c.key) for c in result.changes],
            [
                (sync.DELETE, "aa:00:00:00:00:02 stray"),
                (sync.UPDATE, "aa:00:00:00:00:01 known"),
                (sync.CREATE, "aa:00:00:00:00:04 new"),
            ],
        )
        for change in result.changes:
            clients.apply(client, change)  # type: ignore[arg-type]
        users = {u["mac"]: u for u in client.classic_store["rest/user"]}
        self.assertFalse(users["aa:00:00:00:00:02"]["use_fixedip"])
        self.assertFalse(users["aa:00:00:00:00:02"]["local_dns_record_enabled"])
        self.assertEqual(users["aa:00:00:00:00:01"]["oui"], "Acme")
        self.assertEqual(users["aa:00:00:00:00:04"]["fixed_ip"], "10.2.0.9")
        self.assertEqual(clients.plan(client, leases).changes, [])  # type: ignore[arg-type]


if __name__ == "__main__":
    unittest.main()
