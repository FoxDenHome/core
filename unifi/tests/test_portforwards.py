import unittest
from typing import Any

from unifisync import portforwards, sync

from tests.fakes import FakeClient


def dnat(port: Any, proto: str, to: str, **kw: Any) -> dict[str, Any]:
    return {
        "table": "nat",
        "chain": "port-forward",
        "action": "dnat",
        "dstport": port,
        "protocol": proto,
        "toAddresses": to,
        "comment": "pf",
        **kw,
    }


class TestDesired(unittest.TestCase):
    def test_tcp_udp_merged(self) -> None:
        wanted, warnings = portforwards.desired(
            [
                dnat(3333, "tcp", "10.2.11.31"),
                dnat(3333, "udp", "10.2.11.31"),
                dnat("30000-30199", "tcp", "10.2.11.43"),
                dnat(2222, "tcp", "10.2.11.13", toPorts=22),
                {"table": "filter", "chain": "forward"},
                dnat(None, "tcp", "10.2.0.1"),
            ]
        )
        self.assertEqual(
            sorted(wanted),
            [
                "tcp any:2222 -> 10.2.11.13:22",
                "tcp any:30000-30199 -> 10.2.11.43:30000-30199",
                "tcp_udp any:3333 -> 10.2.11.31:3333",
            ],
        )
        self.assertEqual(len(warnings), 1)


class TestPlan(unittest.TestCase):
    def test_converges_and_prunes(self) -> None:
        client = FakeClient()
        client.classic_store["rest/portforward"] = [
            {
                "_id": "p1",
                "name": "by hand",
                "proto": "tcp",
                "src": "any",
                "dst_port": "80",
                "fwd": "10.2.0.9",
                "fwd_port": "80",
                "enabled": True,
            },
        ]
        rules = [dnat(22, "tcp", "10.2.11.13")]
        result = portforwards.plan(client, rules)  # type: ignore[arg-type]
        self.assertEqual(
            sorted(c.action for c in result.changes), [sync.CREATE, sync.DELETE]
        )
        for change in result.changes:
            portforwards.apply(client, change)  # type: ignore[arg-type]
        self.assertEqual(portforwards.plan(client, rules).changes, [])  # type: ignore[arg-type]


if __name__ == "__main__":
    unittest.main()
