import unittest
from typing import Any

from unifisync import contentfilter, networks, sync

from tests import plans
from tests.fakes import FakeClient


class FakeWithCreate(FakeClient):
    """Rules are created at content-filtering/create"""

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any:
        if endpoint == f"{contentfilter.RESOURCE}/create":
            endpoint = contentfilter.RESOURCE
        return super().v2(method, endpoint, body)


def routers_plan() -> dict[str, Any]:
    plan = plans.plan()
    plan["vlans"].append(plans.vlan("retro", 51))
    return plan


def add_network(client: FakeClient, vlan: int) -> str:
    return client.add(
        networks.RESOURCE, {"purpose": "corporate", "vlan_enabled": True, "vlan": vlan}
    )


class TestContentFilter(unittest.TestCase):
    def converge(self, client: FakeClient) -> sync.Plan:
        p = contentfilter.plan(client, routers_plan())  # type: ignore[arg-type]
        for change in p.changes:
            contentfilter.apply(client, change)  # type: ignore[arg-type]
        return p

    def test_blocks_on_retro_only(self) -> None:
        client = FakeWithCreate()
        add_network(client, 2)
        retro = add_network(client, 51)
        first = self.converge(client)
        self.assertEqual([c.action for c in first.changes], [sync.CREATE])
        (rule,) = client.rows(contentfilter.RESOURCE)
        self.assertEqual(rule["network_ids"], [retro])
        self.assertEqual(rule["client_macs"], [])
        self.assertIn("playstation.net", rule["block_list"])
        self.assertEqual(rule["categories"], ["ADVERTISEMENT"])
        self.assertEqual(rule["schedule"], {"mode": "ALWAYS"})
        self.assertEqual(self.converge(client).changes, [])

    def test_updates_and_prunes(self) -> None:
        client = FakeWithCreate()
        retro = add_network(client, 51)
        client.add(
            contentfilter.RESOURCE,
            {**contentfilter.desired([retro]), "block_list": ["example.org"]},
        )
        client.add(contentfilter.RESOURCE, {"name": "made in the UI"})
        managed = {"name": "from a template", "cloud_template": {"id": "x"}}
        client.add(contentfilter.RESOURCE, managed)
        p = self.converge(client)
        self.assertEqual(
            sorted((c.action, c.key) for c in p.changes),
            [
                (sync.DELETE, "made in the UI"),
                (sync.UPDATE, contentfilter.NAME),
            ],
        )
        names = sorted(r["name"] for r in client.rows(contentfilter.RESOURCE))
        self.assertEqual(names, [contentfilter.NAME, "from a template"])
        self.assertEqual(self.converge(client).changes, [])

    def test_without_network_no_rule(self) -> None:
        client = FakeWithCreate()
        client.add(contentfilter.RESOURCE, contentfilter.desired(["gone"]))
        p = self.converge(client)
        self.assertEqual([c.action for c in p.changes], [sync.DELETE])
        self.assertTrue(any("retro" in w for w in p.warnings))


if __name__ == "__main__":
    unittest.main()
