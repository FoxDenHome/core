import unittest
from typing import Any

from unifisync import contentfilter, networks, sync
from unifisync.contentfilter import Rule

from tests import plans
from tests.fakes import FakeClient

BLOCKED = "blocked domains"


class FakeWithCreate(FakeClient):
    """Rules are created at content-filtering/create"""

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any:
        if endpoint == f"{contentfilter.RESOURCE}/create":
            endpoint = contentfilter.RESOURCE
        return super().v2(method, endpoint, body)


def routers_plan() -> dict[str, Any]:
    plan = plans.plan()
    plan["vlans"].append(plans.vlan("iot", 3))
    plan["vlans"].append(plans.vlan("retro", 51))
    return plan


def add_network(client: FakeClient, vlan: int) -> str:
    return client.add(
        networks.RESOURCE, {"purpose": "corporate", "vlan_enabled": True, "vlan": vlan}
    )


def live_rule(name: str, rule: Rule, ids: list[str]) -> dict[str, Any]:
    return {"name": name, **contentfilter.desired(rule, ids)}


class TestContentFilter(unittest.TestCase):
    def converge(
        self, client: FakeClient, rules: dict[str, Rule] = contentfilter.RULES
    ) -> sync.Plan:
        p = contentfilter.plan(client, routers_plan(), rules)
        for change in p.changes:
            contentfilter.apply(client, change)
        return p

    def test_blocked_domains(self) -> None:
        client = FakeWithCreate()
        add_network(client, 2)
        iot = add_network(client, 3)
        retro = add_network(client, 51)
        first = self.converge(client)
        self.assertEqual([c.action for c in first.changes], [sync.CREATE])
        (rule,) = client.rows(contentfilter.RESOURCE)
        self.assertEqual(rule["name"], BLOCKED)
        self.assertEqual(rule["network_ids"], sorted([iot, retro]))
        self.assertIn("playstation.net", rule["block_list"])
        self.assertIn("nintendo.net", rule["block_list"])
        self.assertNotIn("nintendowifi.net", rule["block_list"])
        self.assertEqual(rule["categories"], ["ADVERTISEMENT"])
        self.assertEqual(rule["client_macs"], [])
        self.assertEqual(rule["schedule"], {"mode": "ALWAYS"})
        self.assertEqual(self.converge(client).changes, [])

    def test_updates_and_prunes(self) -> None:
        client = FakeWithCreate()
        iot = add_network(client, 3)
        retro = add_network(client, 51)
        stale = Rule(networks=["retro"], block_list=["example.org"])
        client.add(contentfilter.RESOURCE, live_rule(BLOCKED, stale, [retro]))
        old_iot = Rule(networks=["iot"])
        client.add(contentfilter.RESOURCE, live_rule("ad blocking", old_iot, [iot]))
        client.add(contentfilter.RESOURCE, {"name": "made in the UI"})
        managed = {"name": "from a template", "cloud_template": {"id": "x"}}
        client.add(contentfilter.RESOURCE, managed)
        p = self.converge(client)
        # Deletes first: iot leaves its old rule before joining another
        self.assertEqual(
            [(c.action, c.key) for c in p.changes],
            [
                (sync.DELETE, "ad blocking"),
                (sync.DELETE, "made in the UI"),
                (sync.UPDATE, BLOCKED),
            ],
        )
        names = sorted(r["name"] for r in client.rows(contentfilter.RESOURCE))
        self.assertEqual(names, [BLOCKED, "from a template"])
        self.assertEqual(self.converge(client).changes, [])

    def test_without_network_no_rule(self) -> None:
        client = FakeWithCreate()
        add_network(client, 3)
        rule = contentfilter.RULES[BLOCKED]
        client.add(contentfilter.RESOURCE, live_rule(BLOCKED, rule, ["gone"]))
        p = self.converge(client)
        self.assertEqual(
            [(c.action, c.key) for c in p.changes], [(sync.UPDATE, BLOCKED)]
        )
        self.assertTrue(any("retro" in w for w in p.warnings))

    def test_rule_spans_networks(self) -> None:
        client = FakeWithCreate()
        iot = add_network(client, 3)
        retro = add_network(client, 51)
        self.converge(client, {"both": Rule(networks=["retro", "iot"])})
        (rule,) = client.rows(contentfilter.RESOURCE)
        self.assertEqual(rule["network_ids"], sorted([iot, retro]))

    def test_refuses_overlap_and_no_category(self) -> None:
        client = FakeWithCreate()
        overlap = {"a": Rule(networks=["iot"]), "b": Rule(networks=["iot"])}
        with self.assertRaisesRegex(ValueError, "iot"):
            self.converge(client, overlap)
        with self.assertRaisesRegex(ValueError, "category"):
            self.converge(client, {"a": Rule(networks=["iot"], categories=[])})


if __name__ == "__main__":
    unittest.main()
