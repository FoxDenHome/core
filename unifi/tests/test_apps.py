import hashlib
import io
import json
import os
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from unifisync import apps, sync

ROOT = "/data/foxden"


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def make_bundle(tmp: Path) -> Path:
    manifest = {
        "root": ROOT,
        "apps": {
            "foxmail": {"uid": 61002, "unit": "foxden-foxmail.service"},
            "dashboard": {
                "uid": 61003,
                "unit": "foxden-dashboard.service",
                "secrets": "dashboard.yaml",
            },
        },
    }
    files = {
        "manifest.json": json.dumps(manifest),
        "netns.sh": "#!/bin/sh\n",
        "restore.sh": "#!/bin/sh\n",
        "users": "foxmail 61002\ndashboard 61003\n",
        "ssh/authorized_keys": "ssh-ed25519 AAAA test\n",
        "units/foxden-restore.service": "restore",
        "units/foxden-netns@.service": "netns",
        "units/foxden-netns-check.service": "check",
        "units/foxden-netns-check.timer": "timer",
        "units/foxden-foxmail.service": "foxmail unit",
        "units/foxden-dashboard.service": "dashboard unit",
        "apps/foxmail/bin/foxMail": "foxmail binary",
        "apps/foxmail/config.yml": "foxmail config",
        "apps/foxmail/net.env": "BRIDGE=br2\n",
        "apps/dashboard/bin/foxden-dashboard": "dashboard binary",
        "apps/dashboard/config.json": "{}",
    }
    for rel, content in files.items():
        path = tmp / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)
    return tmp


def converged(context: apps.Context) -> apps.Live:
    """What the console looks like once everything is installed"""
    files: dict[str, str] = {}
    for rel, data in context.base.items():
        for path in apps._remote_paths(context.root, rel):
            files[path] = sha(data)
    files[apps.KEYS_BLOCK] = sha(context.base["ssh/authorized_keys"])
    units: dict[str, tuple[str, str]] = {
        apps.CHECK_TIMER: ("active", "enabled"),
        apps.RESTORE_UNIT: ("active", "enabled"),
    }
    for name, app in context.apps.items():
        for rel, data in app.files.items():
            for path in apps._remote_paths(context.root, rel):
                files[path] = sha(data)
        if app.secrets is not None:
            files[f"{context.root}/secrets/{name}.env"] = sha(app.secrets)
        units[app.unit] = ("active", "enabled")
    return apps.Live(files, units)


class TestApps(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        bundle = make_bundle(Path(self.tmp.name))
        self.context = apps.read_bundle(bundle, lambda name: b"SECRET='x'\n")

    def changes(self, live: apps.Live) -> list[tuple[str, str, list[str]]]:
        return [
            (c.action, c.key, c.diff) for c in apps.desired_changes(self.context, live)
        ]

    def test_read_bundle(self) -> None:
        dashboard = self.context.apps["dashboard"]
        self.assertEqual(dashboard.uid, 61003)
        self.assertEqual(dashboard.secrets, b"SECRET='x'\n")
        self.assertIn("units/foxden-dashboard.service", dashboard.files)
        self.assertIsNone(self.context.apps["foxmail"].secrets)
        self.assertEqual(set(self.context.base), set(apps.BASE_FILES))

    def test_empty_console(self) -> None:
        self.assertEqual(
            self.changes(apps.Live({}, {})),
            [
                (
                    sync.UPDATE,
                    apps.BASE,
                    [
                        *apps.BASE_FILES,
                        apps.AUTHORIZED_KEYS,
                        apps.CHECK_TIMER,
                        apps.RESTORE_UNIT,
                    ],
                ),
                (sync.CREATE, "dashboard", []),
                (sync.CREATE, "foxmail", []),
            ],
        )

    def test_converged(self) -> None:
        self.assertEqual(self.changes(converged(self.context)), [])

    def test_changed_config_and_secrets(self) -> None:
        live = converged(self.context)
        live.files[f"{ROOT}/apps/foxmail/config.yml"] = "old"
        live.files[f"{ROOT}/secrets/dashboard.env"] = "old"
        self.assertEqual(
            self.changes(live),
            [
                (sync.UPDATE, "dashboard", ["secrets"]),
                (sync.UPDATE, "foxmail", ["apps/foxmail/config.yml"]),
            ],
        )

    def test_firmware_update(self) -> None:
        """/etc/systemd/system was reset, /data kept"""
        live = converged(self.context)
        live.files = {
            k: v for k, v in live.files.items() if not k.startswith(apps.UNITS)
        }
        live.units = {}
        result = self.changes(live)
        self.assertEqual(result[0][1], apps.BASE)
        self.assertEqual(
            result[2],
            (
                sync.UPDATE,
                "foxmail",
                ["units/foxden-foxmail.service", "not running"],
            ),
        )

    def test_keys_changed(self) -> None:
        live = converged(self.context)
        live.files[apps.KEYS_BLOCK] = "old"
        self.assertEqual(
            self.changes(live), [(sync.UPDATE, apps.BASE, [apps.AUTHORIZED_KEYS])]
        )

    def test_unit_copy_missing(self) -> None:
        """The copy restore.sh restores from counts too"""
        live = converged(self.context)
        del live.files[f"{ROOT}/units/foxden-foxmail.service"]
        self.assertEqual(
            self.changes(live),
            [(sync.UPDATE, "foxmail", ["units/foxden-foxmail.service"])],
        )

    def test_stopped(self) -> None:
        live = converged(self.context)
        live.units["foxden-foxmail.service"] = ("failed", "enabled")
        self.assertEqual(
            self.changes(live), [(sync.UPDATE, "foxmail", ["not running"])]
        )

    def test_removed_app(self) -> None:
        live = converged(self.context)
        live.files[f"{apps.UNITS}/foxden-old.service"] = "x"
        live.files[f"{ROOT}/units/foxden-old.service"] = "x"
        live.files[f"{ROOT}/units/foxden-older.service"] = "x"
        self.assertEqual(
            self.changes(live),
            [(sync.DELETE, "old", []), (sync.DELETE, "older", [])],
        )

    def test_install_payload(self) -> None:
        sent: list[tuple[str, bytes]] = []
        with mock.patch.object(
            apps,
            "remote",
            lambda target, script, stdin=b"": sent.append((script, stdin)),
        ):
            apps.apply(sync.Change(apps.KIND, sync.CREATE, "dashboard"), self.context)
        script, payload = sent[0]
        self.assertIn("app=dashboard", script)
        # foxIngress keeps its connections over a restart, but not a stop and start
        self.assertNotIn('systemctl stop "$unit"', script)
        self.assertIn('systemctl restart "$unit"', script)
        with tarfile.open(fileobj=io.BytesIO(payload)) as tar:
            modes = {m.name: m.mode for m in tar.getmembers()}
        self.assertEqual(modes["secrets/dashboard.env"], 0o600)
        self.assertEqual(modes["apps/dashboard/bin/foxden-dashboard"], 0o755)
        self.assertEqual(modes["apps/dashboard/config.json"], 0o644)


class TestHelpers(unittest.TestCase):
    def test_render_env(self) -> None:
        self.assertEqual(
            apps.render_env({"B": "two words", "A": "x$y\\z"}),
            b"A='x$y\\z'\nB='two words'\n",
        )
        with self.assertRaises(ValueError):
            apps.render_env({"A": "it's"})
        with self.assertRaises(ValueError):
            apps.render_env({"A-B": "x"})

    def test_parse_live(self) -> None:
        live = apps.parse_live(
            "abc  /data/foxden/netns.sh\n"
            "def  /etc/systemd/system/foxden-foxmail.service\n"
            "unit foxden-foxmail.service active enabled\n"
            "unit foxden-netns-check.timer inactive\n"
        )
        self.assertEqual(
            live.files,
            {
                "/data/foxden/netns.sh": "abc",
                "/etc/systemd/system/foxden-foxmail.service": "def",
            },
        )
        self.assertEqual(
            live.units,
            {
                "foxden-foxmail.service": ("active", "enabled"),
                "foxden-netns-check.timer": ("inactive", ""),
            },
        )

    def test_ssh_target(self) -> None:
        for host, want in (
            ("router.foxden.network", "root@router.foxden.network"),
            ("10.2.0.1:443", "root@10.2.0.1"),
            ("[fd2c::1]:443", "root@fd2c::1"),
        ):
            with mock.patch.dict(os.environ, {"UNIFI_HOST": host}, clear=True):
                self.assertEqual(apps.ssh_target(), want)
        with mock.patch.dict(os.environ, {"UNIFI_SSH": "admin@udm"}):
            self.assertEqual(apps.ssh_target(), "admin@udm")


if __name__ == "__main__":
    unittest.main()
