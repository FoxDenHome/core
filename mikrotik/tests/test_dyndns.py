import unittest
from os.path import join as path_join
from tempfile import TemporaryDirectory
from unittest.mock import patch

from configure import dyndns
from configure.util import MTikRouter

ROUTER_HOST = "router.foxden.network"


def make_router() -> MTikRouter:
    return MTikRouter(
        host=ROUTER_HOST,
        vrrp_priority_online=50,
        vrrp_priority_offline=10,
    )


CLOUDNS = {
    "dynamic-keys": {
        ROUTER_HOST: "c4",
        "wan.foxden.network": "w4",
        "alpha.foxden.network": "a4",
        "router-backup.foxden.network": "other4",
    },
}


class TestDyndns(unittest.TestCase):
    def setUp(self) -> None:
        patcher = patch.object(dyndns, "_cloudns_cache", CLOUDNS)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_write_all_hosts_skips_special_and_sorts(self) -> None:
        self.assertEqual(
            dyndns.write_all_hosts("  "),
            [
                '  $dyndnsUpdate host="alpha.foxden.network" key="a4" ipaddr=$ipaddr\n',
                '  $dyndnsUpdate host="wan.foxden.network" key="w4" ipaddr=$ipaddr\n',
            ],
        )

    def test_make_script_from_repo_template(self) -> None:
        router = make_router()
        dyndns.make_dyndns_script(router)
        self.assertEqual(len(router.scripts), 1)
        script = next(iter(router.scripts))
        self.assertEqual(script.name, dyndns.MAIN_SCRIPT)
        self.assertEqual(script.schedule, "5m")
        self.assertNotIn("# HOSTS #", script.source)
        self.assertNotIn("# SPECIAL HOSTS #", script.source)
        self.assertIn(
            f'$dyndnsUpdate host="{ROUTER_HOST}" key="c4" ipaddr=$ipaddr\n',
            script.source,
        )
        self.assertIn('host="wan.foxden.network"', script.source)
        # The other router updates its own name
        self.assertNotIn("other4", script.source)
        self.assertNotIn("ip6", script.source)

    def make_with_template(self, template: str) -> MTikRouter:
        router = make_router()
        with TemporaryDirectory() as tmp:
            path = path_join(tmp, "template.rsc")
            with open(path, "w") as f:
                f.write(template)
            with patch.object(dyndns, "TEMPLATE", path):
                dyndns.make_dyndns_script(router)
        return router

    def test_preserves_indentation(self) -> None:
        router = self.make_with_template("a\n    # HOSTS #\n\t# SPECIAL HOSTS #\nb\n")
        lines = next(iter(router.scripts)).source.splitlines()
        self.assertEqual(lines[0], "a")
        self.assertTrue(lines[1].startswith('    $dyndnsUpdate host="alpha'))
        self.assertTrue(lines[2].startswith('    $dyndnsUpdate host="wan'))
        self.assertTrue(lines[3].startswith(f'\t$dyndnsUpdate host="{ROUTER_HOST}"'))
        self.assertEqual(lines[4], "b")

    def test_template_errors(self) -> None:
        with self.assertRaises(RuntimeError):
            self.make_with_template("nothing here\n")
        with self.assertRaises(RuntimeError):
            self.make_with_template("# HOSTS #\n# HOSTS #\n")

    def test_duplicate_special_hosts_errors(self) -> None:
        with self.assertRaises(RuntimeError):
            self.make_with_template("# HOSTS #\n# SPECIAL HOSTS #\n# SPECIAL HOSTS #\n")


if __name__ == "__main__":
    unittest.main()
