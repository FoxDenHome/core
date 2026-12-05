import unittest

from unifisync import blocklists, firewall, sync

from tests import plans
from tests.fakes import FakeClient
from tests.test_firewall import ZONES

LIST = """\
- name: example-cloud
  action: DENY
  remote_addresses:
    - 2001:db8::/32
    - 198.51.100.7/32
    - "192.0.2.0/24"
    - 203.0.113.1/24
"""


class TestParse(unittest.TestCase):
    def test_parse(self) -> None:
        self.assertEqual(
            blocklists.parse(LIST),
            ["2001:db8::/32", "198.51.100.7/32", "192.0.2.0/24", "203.0.113.0/24"],
        )

    def test_ipv4_members(self) -> None:
        self.assertEqual(
            blocklists.ipv4_members(blocklists.parse(LIST)),
            ["192.0.2.0/24", "198.51.100.7", "203.0.113.0/24"],
        )


class TestPlan(unittest.TestCase):
    def make_client(self) -> FakeClient:
        client = FakeClient()
        for key, zone_id in ZONES.items():
            client.add("firewall/zone", {"_id": zone_id, "zone_key": key})
        client.add(
            firewall.RESOURCE,
            {
                "name": "from a port forward",
                "origin_type": "PORT_FORWARD",
                "index": 10001,
                "source": {"zone_id": "ze"},
                "destination": {"zone_id": "zi"},
            },
        )
        client.add(
            blocklists.RESOURCE,
            {"name": "someone else's", "group_type": "address-group"},
        )
        return client

    def run_plan(self, client: FakeClient, blocked: dict[str, list[str]]) -> sync.Plan:
        result, context = firewall.plan(client, [], plans.plan(), blocked)  # type: ignore[arg-type]
        for change in sorted(result.changes, key=firewall.sort_key):
            firewall.apply(client, change, context)  # type: ignore[arg-type]
        return result

    def test_converges(self) -> None:
        client = self.make_client()
        blocked = {"example-cloud": ["192.0.2.0/24", "198.51.100.7"]}
        first = self.run_plan(client, blocked)
        self.assertIn(
            (blocklists.KIND, sync.CREATE, "example-cloud"),
            [(c.kind, c.action, c.key) for c in first.changes],
        )
        groups = {g["name"]: g for g in client.rows(blocklists.RESOURCE)}
        self.assertIn("someone else's", groups)
        group = groups["example-cloud"]
        self.assertEqual(group["group_members"], blocked["example-cloud"])

        in_pair = sorted(
            (
                p
                for p in client.rows(firewall.RESOURCE)
                if (p["source"]["zone_id"], p["destination"]["zone_id"]) == ("ze", "zi")
            ),
            key=lambda p: p["index"],
        )
        block = in_pair[0]
        self.assertTrue(block["name"].startswith("blocked example-cloud "))
        self.assertEqual(block["action"], "BLOCK")
        self.assertEqual(block["connection_states"], ["NEW"])
        self.assertEqual(block["source"]["matching_target_type"], "OBJECT")
        self.assertEqual(block["source"]["ip_group_id"], group["_id"])
        self.assertEqual(in_pair[1]["name"], "from a port forward")

        second, _ = firewall.plan(client, [], plans.plan(), blocked)  # type: ignore[arg-type]
        self.assertEqual(second.changes, [])

        # A changed list updates the group in place, the policy stays
        blocked = {"example-cloud": ["192.0.2.0/24"]}
        third = self.run_plan(client, blocked)
        self.assertEqual(
            [(c.kind, c.action, c.diff) for c in third.changes],
            [(blocklists.KIND, sync.UPDATE, ["+0", "-1"])],
        )
        fourth, _ = firewall.plan(client, [], plans.plan(), blocked)  # type: ignore[arg-type]
        self.assertEqual(fourth.changes, [])


if __name__ == "__main__":
    unittest.main()
