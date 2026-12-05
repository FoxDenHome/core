import unittest

from unifisync import sync


class TestDifferences(unittest.TestCase):
    def test_only_wanted_keys_compared(self) -> None:
        self.assertEqual(sync.differences({"a": 1}, {"a": 1, "b": 2}), [])

    def test_nested_path(self) -> None:
        self.assertEqual(sync.differences({"a": {"b": 1}}, {"a": {"b": 2}}), ["a.b"])

    def test_missing_key(self) -> None:
        self.assertEqual(sync.differences({"a": 1}, {}), ["a"])

    def test_list_order_ignored(self) -> None:
        self.assertEqual(
            sync.differences([1, 2, {"x": 1}], [{"x": 1, "y": 0}, 2, 1]), []
        )

    def test_list_length(self) -> None:
        self.assertEqual(sync.differences({"l": [1]}, {"l": [1, 1]}), ["l"])

    def test_strings_without_case(self) -> None:
        self.assertEqual(sync.differences({"name": "TCP"}, {"name": "tcp"}), [])

    def test_bool_is_not_int(self) -> None:
        self.assertEqual(sync.differences({"a": True}, {"a": 1}), ["a"])


class TestMerge(unittest.TestCase):
    def test_keeps_unmanaged_and_drops_read_only(self) -> None:
        live = {"_id": "x", "index": 3, "name": "a", "mdns": True, "sub": {"k": 1}}
        out = sync.merge(live, {"name": "b", "sub": {"j": 2}})
        self.assertEqual(out, {"name": "b", "mdns": True, "sub": {"k": 1, "j": 2}})

    def test_discriminator_change_replaces(self) -> None:
        live = {"dst": {"matching_target": "WEB", "web_domains": ["a"]}}
        wanted = {"dst": {"matching_target": "IP", "ips": ["10.0.0.1"]}}
        self.assertEqual(sync.merge(live, wanted), wanted)


class TestReconcile(unittest.TestCase):
    def test_create_update_delete(self) -> None:
        changes = sync.reconcile(
            "k",
            {"new": {"v": 1}, "same": {"v": 1}, "changed": {"v": 2}},
            {
                "same": ("1", {"v": 1}),
                "changed": ("2", {"v": 1, "extra": True}),
                "stray": ("3", {"v": 9}),
                "kept": ("4", {"v": 9}),
            },
            prunable={"stray", "same"},
        )
        got = {(c.action, c.key) for c in changes}
        self.assertEqual(
            got,
            {(sync.CREATE, "new"), (sync.UPDATE, "changed"), (sync.DELETE, "stray")},
        )
        update = next(c for c in changes if c.action == sync.UPDATE)
        self.assertEqual(update.body, {"v": 2, "extra": True})
        self.assertEqual(update.entity_id, "2")


if __name__ == "__main__":
    unittest.main()
