import unittest

from unifisync import ddns, sync

from tests.fakes import FakeClient

KEYS = {"router.foxden.network": "KEY1"}


def entry(host: str, key: str, **kw: object) -> dict[str, object]:
    return {
        "service": "custom",
        "interface": "wan",
        "host_name": host,
        "login": "foxden",
        "server": f"ipv4.cloudns.net/api/dynamicURL/?q={key}&host=",
        **kw,
    }


class TestPlan(unittest.TestCase):
    def test_no_keys_leaves_alone(self) -> None:
        client = FakeClient()
        client.add(ddns.RESOURCE, entry("wan.foxden.network", "OLD"))
        no_keys: tuple[dict[str, str] | None, ...] = (None, {})
        for keys in no_keys:
            p = ddns.plan(client, keys)
            self.assertEqual(p.changes, [])
            self.assertEqual(len(p.warnings), 1)

    def test_creates_and_prunes(self) -> None:
        client = FakeClient()
        client.add(ddns.RESOURCE, entry("wan.foxden.network", "OLD"))
        p = ddns.plan(client, KEYS)
        actions = sorted((c.action, c.key) for c in p.changes)
        self.assertEqual(
            actions,
            [
                (sync.CREATE, "router.foxden.network"),
                (sync.DELETE, "wan.foxden.network"),
            ],
        )
        for change in p.changes:
            ddns.apply(client, change)
        rows = client.rows(ddns.RESOURCE)
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["x_password"], "KEY1")
        self.assertEqual(ddns.plan(client, KEYS).changes, [])

    def test_secret_not_returned(self) -> None:
        client = FakeClient()
        client.add(ddns.RESOURCE, entry("router.foxden.network", "KEY1"))
        self.assertEqual(ddns.plan(client, KEYS).changes, [])

    def test_key_changed(self) -> None:
        client = FakeClient()
        client.add(ddns.RESOURCE, entry("router.foxden.network", "OLD"))
        p = ddns.plan(client, KEYS)
        self.assertEqual([c.action for c in p.changes], [sync.UPDATE])
        body = p.changes[0].body
        assert body is not None
        self.assertEqual(body["x_password"], "KEY1")
        self.assertIn("q=KEY1", body["server"])


if __name__ == "__main__":
    unittest.main()
