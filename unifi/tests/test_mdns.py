import copy
import unittest
from typing import Any

from unifisync import mdns, networks, sync

from tests import plans
from tests.fakes import FakeClient


class FakeWithConfig(FakeClient):
    """With the v2 global network config, a single object"""

    def __init__(self) -> None:
        super().__init__()
        self.config: dict[str, Any] = {
            "mdns_enabled_for": "all",
            "mdns_enabled_for_network_ids": [],
            "igmp_snooping_for": "all",
        }

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any:
        if endpoint != mdns.NETWORKS_ENDPOINT:
            return super().v2(method, endpoint, body)
        self.calls.append((f"v2 {method}", endpoint))
        if method == "PUT":
            self.config = copy.deepcopy(body)
        return copy.deepcopy(self.config)


def routers_plan() -> dict[str, Any]:
    plan = plans.plan()
    plan["vlans"].insert(2, plans.vlan("iot", 3))
    for vlan in plan["vlans"]:
        vlan["mdns"] = vlan["name"] in ("lan", "iot")
    return plan


def with_networks(client: FakeClient, vlans: list[int]) -> dict[int, str]:
    return {
        vlan: client.add(
            networks.RESOURCE,
            {"purpose": "corporate", "vlan_enabled": vlan != 1, "vlan": vlan},
        )
        for vlan in vlans
    }


class TestMdns(unittest.TestCase):
    def changes(self, client: FakeClient) -> list[tuple[str, str, list[str]]]:
        return [
            (c.kind, c.action, c.diff)
            for c in mdns.plan(client, routers_plan()).changes
        ]

    def apply_all(self, client: FakeClient) -> None:
        for change in mdns.plan(client, routers_plan()).changes:
            mdns.apply(client, change)

    def test_mdns_vlans(self) -> None:
        self.assertEqual(mdns.mdns_vlans(routers_plan()), ["2", "3"])

    def test_creates_and_selects_networks(self) -> None:
        client = FakeWithConfig()
        ids = with_networks(client, [1, 2, 3, 7])
        self.assertEqual(
            self.changes(client),
            [
                (mdns.SETTING_KIND, sync.CREATE, []),
                (
                    mdns.NETWORKS_KIND,
                    sync.UPDATE,
                    ["mdns_enabled_for", "mdns_enabled_for_network_ids"],
                ),
            ],
        )
        self.apply_all(client)
        self.assertEqual(self.changes(client), [])
        setting = client.rows("get/setting")[0]
        self.assertEqual((setting["key"], setting["mode"]), ("mdns", "all"))
        self.assertEqual(client.config["mdns_enabled_for"], "some")
        self.assertEqual(
            sorted(client.config["mdns_enabled_for_network_ids"]),
            sorted([ids[2], ids[3]]),
        )
        # The rest of the object is written back as it was
        self.assertEqual(client.config["igmp_snooping_for"], "all")

    def test_updates_mode_keeps_services(self) -> None:
        client = FakeWithConfig()
        ids = with_networks(client, [2, 3])
        client.add(
            "get/setting",
            {"key": "mdns", "mode": "custom", "custom_services": [], "other": 1},
        )
        client.config.update(
            mdns_enabled_for="some",
            mdns_enabled_for_network_ids=[ids[3], ids[2]],
        )
        self.assertEqual(
            self.changes(client), [(mdns.SETTING_KIND, sync.UPDATE, ["mode"])]
        )
        self.apply_all(client)
        self.assertEqual(self.changes(client), [])
        self.assertEqual(client.rows("get/setting")[0]["other"], 1)

    def test_missing_network_warns(self) -> None:
        client = FakeWithConfig()
        ids = with_networks(client, [2])
        p = mdns.plan(client, routers_plan())
        self.assertEqual(len(p.warnings), 1)
        self.assertIn("VLAN 3", p.warnings[0])
        body = next(c.body for c in p.changes if c.kind == mdns.NETWORKS_KIND)
        assert body is not None
        self.assertEqual(body["mdns_enabled_for_network_ids"], [ids[2]])


if __name__ == "__main__":
    unittest.main()
