import unittest

from unifisync import snmp, sync

from tests.fakes import FakeClient


def devices(client: FakeClient) -> None:
    for name, contact, location in (
        ("switch-rack", "unifi@foxden.network", "Server room"),
        ("switch-den-desk", "", ""),
        ("unifi", "snmp@foxden.network", "FoxDen "),  # stray space only
    ):
        client.add(
            "stat/device",
            {
                "name": name,
                "snmp_contact": contact,
                "snmp_location": location,
                "uptime": 5,
            },
        )
    client.add("stat/device", {"name": "no-agent"})
    client.add(
        "stat/device",
        {"name": "offline", "state": 0, "snmp_contact": "", "snmp_location": ""},
    )


class TestSnmp(unittest.TestCase):
    def changes(
        self, client: FakeClient, community: str | None = "c0mm"
    ) -> list[tuple[str, str, str, list[str]]]:
        p = snmp.plan(client, community)
        return [(c.kind, c.action, c.key, c.diff) for c in p.changes]

    def test_converges(self) -> None:
        client = FakeClient()
        devices(client)
        self.assertEqual(
            self.changes(client),
            [
                (snmp.SETTING_KIND, sync.CREATE, "snmp", []),
                (
                    snmp.DEVICE_KIND,
                    sync.UPDATE,
                    "switch-den-desk",
                    ["snmp_contact", "snmp_location"],
                ),
                (
                    snmp.DEVICE_KIND,
                    sync.UPDATE,
                    "switch-rack",
                    ["snmp_contact", "snmp_location"],
                ),
            ],
        )
        for change in snmp.plan(client, "c0mm").changes:
            snmp.apply(client, change)
        self.assertEqual(self.changes(client), [])
        setting = client.rows("get/setting")[0]
        self.assertEqual(
            {k: setting[k] for k in ("key", "enabled", "community", "enabledV3")},
            {"key": "snmp", "enabled": True, "community": "c0mm", "enabledV3": False},
        )
        rack = next(d for d in client.rows("stat/device") if d["name"] == "switch-rack")
        # Partial PUT: only the two fields change, the rest stays
        self.assertEqual(
            (rack["snmp_contact"], rack["snmp_location"], rack["uptime"]),
            ("snmp@foxden.network", "FoxDen", 5),
        )
        self.assertIn(("PUT", f"rest/device/{rack['_id']}"), client.calls)

    def test_community_changed(self) -> None:
        client = FakeClient()
        client.add(
            "get/setting",
            {"key": "snmp", "enabled": True, "community": "old", "enabledV3": True},
        )
        change = snmp.plan(client, "new").changes[0]
        # The diff names the field, never its value
        self.assertEqual(
            (change.action, change.diff), (sync.UPDATE, ["community", "enabledV3"])
        )
        self.assertNotIn("new", change.describe())

    def test_offline_skipped(self) -> None:
        client = FakeClient()
        devices(client)
        p = snmp.plan(client, "c0mm")
        self.assertNotIn("offline", [c.key for c in p.changes])
        self.assertEqual(p.warnings, ["skipped offline: offline, retried next run"])

    def test_no_secrets(self) -> None:
        client = FakeClient()
        devices(client)
        p = snmp.plan(client, None)
        self.assertEqual(len(p.warnings), 2)  # no community, and the offline device
        self.assertTrue(all(c.kind == snmp.DEVICE_KIND for c in p.changes))


if __name__ == "__main__":
    unittest.main()
