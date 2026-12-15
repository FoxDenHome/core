import unittest
from typing import Any

from unifisync import contentfilter, networks, sync
from unifisync.contentfilter import Rule

from tests import plans
from tests.fakes import FakeClient

RETRO = "blocked domains"
IOT = "ad blocking"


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
        p = contentfilter.plan(client, routers_plan(), rules)  # type: ignore[arg-type]
        for change in p.changes:
            contentfilter.apply(client, change)  # type: ignore[arg-type]
        return p

    def test_rules_per_network(self) -> None:
        client = FakeWithCreate()
        add_network(client, 2)
        iot = add_network(client, 3)
        retro = add_network(client, 51)
        first = self.converge(client)
        self.assertEqual([c.action for c in first.changes], [sync.CREATE] * 2)
        rules = {r["name"]: r for r in client.rows(contentfilter.RESOURCE)}
        self.assertEqual(sorted(rules), [IOT, RETRO])

        self.assertEqual(rules[RETRO]["network_ids"], [retro])
        self.assertIn("playstation.net", rules[RETRO]["block_list"])
        self.assertEqual(rules[RETRO]["categories"], ["ADVERTISEMENT"])

        self.assertEqual(rules[IOT]["network_ids"], [iot])
        self.assertEqual(rules[IOT]["block_list"], [])
        self.assertEqual(rules[IOT]["categories"], ["ADVERTISEMENT"])

        for rule in rules.values():
            self.assertEqual(rule["client_macs"], [])
            self.assertEqual(rule["schedule"], {"mode": "ALWAYS"})
        self.assertEqual(self.converge(client).changes, [])

    def test_updates_and_prunes(self) -> None:
        client = FakeWithCreate()
        add_network(client, 3)
        retro = add_network(client, 51)
        stale = Rule(networks=["retro"], block_list=["example.org"])
        client.add(contentfilter.RESOURCE, live_rule(RETRO, stale, [retro]))
        client.add(contentfilter.RESOURCE, {"name": "made in the UI"})
        managed = {"name": "from a template", "cloud_template": {"id": "x"}}
        client.add(contentfilter.RESOURCE, managed)
        p = self.converge(client)
        self.assertEqual(
            sorted((c.action, c.key) for c in p.changes),
            [
                (sync.CREATE, IOT),
                (sync.DELETE, "made in the UI"),
                (sync.UPDATE, RETRO),
            ],
        )
        names = sorted(r["name"] for r in client.rows(contentfilter.RESOURCE))
        self.assertEqual(names, [IOT, RETRO, "from a template"])
        self.assertEqual(self.converge(client).changes, [])

    def test_without_network_no_rule(self) -> None:
        client = FakeWithCreate()
        add_network(client, 3)
        rule = contentfilter.RULES[RETRO]
        client.add(contentfilter.RESOURCE, live_rule(RETRO, rule, ["gone"]))
        p = self.converge(client)
        self.assertEqual(
            sorted((c.action, c.key) for c in p.changes),
            [(sync.CREATE, IOT), (sync.DELETE, RETRO)],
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
