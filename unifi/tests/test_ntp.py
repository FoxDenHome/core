import unittest

from unifisync import ntp, sync

from tests.fakes import FakeClient


class TestNtp(unittest.TestCase):
    def changes(self, client: FakeClient) -> list[tuple[str, list[str]]]:
        return [(c.action, c.diff) for c in ntp.plan(client).changes]

    def test_creates(self) -> None:
        client = FakeClient()
        self.assertEqual(self.changes(client), [(sync.CREATE, [])])
        for change in ntp.plan(client).changes:
            ntp.apply(client, change)
        self.assertEqual(self.changes(client), [])
        setting = client.rows("get/setting")[0]
        self.assertEqual(
            {k: setting[k] for k in ("key", "setting_preference", "ntp_server_1")},
            {
                "key": "ntp",
                "setting_preference": "manual",
                "ntp_server_1": "10.1.0.123",
            },
        )

    def test_auto_and_extra_server(self) -> None:
        client = FakeClient()
        client.add(
            "get/setting",
            {
                "key": "ntp",
                "setting_preference": "auto",
                "ntp_server_1": "10.2.1.123",
                "ntp_server_2": "pool.ntp.org",
                "ntp_server_3": "time.apple.com",
                "other": 1,
            },
        )
        self.assertEqual(
            self.changes(client),
            [(sync.UPDATE, ["setting_preference", "ntp_server_1", "ntp_server_3"])],
        )
        for change in ntp.plan(client).changes:
            ntp.apply(client, change)
        self.assertEqual(self.changes(client), [])
        setting = client.rows("get/setting")[0]
        self.assertEqual((setting["ntp_server_3"], setting["other"]), ("", 1))

    def test_missing_slots_are_empty(self) -> None:
        client = FakeClient()
        client.add(
            "get/setting",
            {
                "key": "ntp",
                "setting_preference": "manual",
                "ntp_server_1": "10.1.0.123",
                "ntp_server_2": "pool.ntp.org",
                "ntp_server_3": None,
            },
        )
        self.assertEqual(self.changes(client), [])


if __name__ == "__main__":
    unittest.main()
