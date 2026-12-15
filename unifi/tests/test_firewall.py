import unittest

from unifisync import firewall, sync

from tests import plans
from tests.fakes import FakeClient

ZONES = {"internal": "zi", "external": "ze", "vpn": "zv"}


def raw(**kw: object) -> dict[str, object]:
    return {
        "table": "filter",
        "chain": "forward",
        "action": "accept",
        "comment": "",
        **kw,
    }


class TestNormalize(unittest.TestCase):
    def test_families(self) -> None:
        r4 = firewall.normalize(raw(destination="10.2.0.5", dstport=80, protocol="tcp"))
        assert isinstance(r4, firewall.Rule)
        self.assertEqual(r4.family, firewall.IPV4)
        self.assertEqual(r4.dstports, ("80",))
        r6 = firewall.normalize(raw(source="fd2c:f4cb:63be::/60"))
        assert isinstance(r6, firewall.Rule)
        self.assertEqual(r6.family, firewall.IPV6)
        both = firewall.normalize(raw(protocol="udp", dstport=161))
        assert isinstance(both, firewall.Rule)
        self.assertEqual(both.family, firewall.BOTH)

    def test_unmappable(self) -> None:
        self.assertIsInstance(firewall.normalize(raw(chain="input")), str)
        self.assertIsInstance(firewall.normalize(raw(action="jump")), str)
        self.assertIsInstance(
            firewall.normalize(raw(source="10.0.0.0/8", destination="fd2c::1")), str
        )


class TestMergePorts(unittest.TestCase):
    def test_merges_within_action_runs(self) -> None:
        rules = [
            firewall.Rule(
                family="IPV4",
                action="ALLOW",
                protocol="tcp",
                destination="10.2.0.5",
                dstports=("80",),
                comments=("http",),
            ),
            firewall.Rule(
                family="IPV4",
                action="ALLOW",
                protocol="tcp",
                destination="10.2.0.5",
                dstports=("443",),
                comments=("https",),
            ),
            firewall.Rule(
                family="IPV4",
                action="REJECT",
                protocol="tcp",
                destination="10.2.0.5",
                dstports=("22",),
            ),
            firewall.Rule(
                family="IPV4",
                action="ALLOW",
                protocol="tcp",
                destination="10.2.0.5",
                dstports=("8080",),
            ),
        ]
        merged = firewall.merge_ports(rules)
        self.assertEqual(
            [r.dstports for r in merged], [("80", "443"), ("22",), ("8080",)]
        )
        self.assertEqual(merged[0].comments, ("http", "https"))

    def test_any_port_not_merged_with_ports(self) -> None:
        rules = [
            firewall.Rule(family="IPV4", action="ALLOW", destination="10.5.10.1"),
            firewall.Rule(
                family="IPV4", action="ALLOW", destination="10.5.10.1", protocol=None
            ),
        ]
        self.assertEqual(len(firewall.merge_ports(rules)), 1)


class TestPolicyBody(unittest.TestCase):
    def test_shape(self) -> None:
        rule = firewall.Rule(
            family="IPV4",
            action="ALLOW",
            protocol="tcp",
            source="10.0.0.0/8",
            destination="10.2.11.1/32",
            dstports=("445", "30000-30199"),
            comments=("smb",),
        )
        body = firewall.policy_body(rule, ZONES)
        assert isinstance(body, dict)
        self.assertEqual(body["action"], "ALLOW")
        self.assertTrue(body["create_allow_respond"])
        self.assertEqual((body["ip_version"], body["protocol"]), ("IPV4", "tcp"))
        self.assertEqual(body["connection_state_type"], "ALL")
        self.assertEqual(
            body["source"],
            {
                "zone_id": "zi",
                "matching_target": "IP",
                "matching_target_type": "SPECIFIC",
                "ips": ["10.0.0.0/8"],
                "match_opposite_ips": False,
                "port_matching_type": "ANY",
                "match_opposite_ports": False,
            },
        )
        dest = body["destination"]
        self.assertEqual(dest["zone_id"], "zi")
        self.assertEqual(dest["ips"], ["10.2.11.1"])
        self.assertEqual(
            (dest["port_matching_type"], dest["port"]),
            ("SPECIFIC", "445,30000-30199"),
        )
        self.assertTrue(body["name"].startswith("smb "))

    def test_port_only_destination(self) -> None:
        rule = firewall.Rule(
            family="IPV4",
            action="ALLOW",
            protocol="udp",
            source="10.2.11.21",
            dstports=("161",),
        )
        body = firewall.policy_body(rule, ZONES)
        assert isinstance(body, dict)
        self.assertEqual(body["destination"]["matching_target"], "ANY")
        self.assertEqual(body["destination"]["port"], "161")

    def test_domains(self) -> None:
        body = firewall.policy_body(firewall.EXTRA[0], ZONES)
        assert isinstance(body, dict)
        self.assertEqual(body["action"], "REJECT")
        self.assertFalse(body["create_allow_respond"])
        self.assertEqual(body["destination"]["zone_id"], "ze")
        self.assertEqual(body["destination"]["matching_target"], "WEB")
        self.assertIn("playstation.net", body["destination"]["web_domains"])

    def test_name_tracks_content(self) -> None:
        a = firewall.Rule(
            family="IPV4",
            action="ALLOW",
            protocol="tcp",
            destination="10.2.0.5",
            dstports=("80",),
        )
        b = firewall.Rule(
            family="IPV4",
            action="ALLOW",
            protocol="tcp",
            destination="10.2.0.5",
            dstports=("81",),
        )
        body_a = firewall.policy_body(a, ZONES)
        body_b = firewall.policy_body(b, ZONES)
        assert isinstance(body_a, dict) and isinstance(body_b, dict)
        self.assertNotEqual(body_a["name"], body_b["name"])
        self.assertEqual(body_a["name"], firewall.policy_body(a, ZONES)["name"])  # type: ignore[index]
        self.assertTrue(body_a["name"].startswith("10.2.0.5 tcp/80 "))

    def test_unsupported_protocol(self) -> None:
        rule = firewall.Rule(family="BOTH", action="ALLOW", protocol="icmp")
        self.assertIsInstance(firewall.policy_body(rule, ZONES), str)


class TestDesiredRules(unittest.TestCase):
    def test_order_zones_and_skips(self) -> None:
        rules, warnings = firewall.desired_rules(
            [
                raw(destination="10.2.11.8", dstport=80, protocol="tcp", comment="web"),
                raw(destination="10.99.2.2", dstport=22, protocol="tcp", comment="s2s"),
                raw(source="10.2.11.21", dstport=161, protocol="udp", comment="snmp"),
                raw(destination="172.17.0.0/16", comment="containers"),
                {"table": "nat", "chain": "port-forward", "action": "dnat"},
            ],
            plans.plan(),
        )
        self.assertEqual(
            [(r.destination_zone, r.comments[0]) for r in rules],
            [
                ("internal", "icmp"),
                ("internal", "icmpv6"),
                ("internal", "web"),
                ("internal", "snmp"),
                ("internal", "cghmn"),
                ("internal", "default reject"),
                ("vpn", "icmp"),
                ("vpn", "icmpv6"),
                ("vpn", "s2s"),
                ("vpn", "snmp"),
                ("vpn", "cghmn"),
                ("vpn", "default reject"),
                ("external", "blocked domains"),
            ],
        )
        self.assertEqual(len(warnings), 1)
        self.assertIn("172.17.0.0/16", warnings[0])

    def test_supernet_destination(self) -> None:
        # The s2s-network rules: 10/8 mapped into IPv6, spanning the tunnels
        rules, warnings = firewall.desired_rules(
            [
                raw(destination="fd2c:f4cb:63be::a00:0/104", comment="s2s6"),
                raw(destination="10.0.0.0/8", comment="all10"),
            ],
            plans.plan(),
        )
        self.assertEqual(warnings, [])
        nix = [
            (r.destination_zone, r.comments[0])
            for r in rules
            if r.comments[0] in ("s2s6", "all10")
        ]
        self.assertEqual(
            nix, [("internal", "all10"), ("vpn", "s2s6"), ("vpn", "all10")]
        )

    def test_default_reject_only_new(self) -> None:
        reject = firewall.policy_body(firewall.TAIL[-1], ZONES)
        assert isinstance(reject, dict)
        self.assertEqual(reject["connection_state_type"], "CUSTOM")
        self.assertEqual(reject["connection_states"], ["NEW", "INVALID"])


class TestPlan(unittest.TestCase):
    def make_client(self) -> FakeClient:
        client = FakeClient()
        for key, zone_id in ZONES.items():
            client.add("firewall/zone", {"_id": zone_id, "zone_key": key})
        for pair in (("zi", "zi"), ("zi", "zv"), ("zi", "ze")):
            client.add(
                firewall.RESOURCE,
                {
                    "name": "Allow All",
                    "predefined": True,
                    "index": 30000,
                    "source": {"zone_id": pair[0]},
                    "destination": {"zone_id": pair[1]},
                },
            )
        client.add(
            firewall.RESOURCE,
            {
                "name": "made in the UI",
                "index": 10000,
                "source": {"zone_id": "zi"},
                "destination": {"zone_id": "zi"},
            },
        )
        client.add(
            firewall.RESOURCE,
            {
                "name": "from a port forward",
                "origin_type": "PORT_FORWARD",
                "index": 10001,
                "source": {"zone_id": "zi"},
                "destination": {"zone_id": "zi"},
            },
        )
        return client

    def run_plan(self, client: FakeClient, rules: list[dict[str, object]]) -> sync.Plan:
        result, context = firewall.plan(client, rules, plans.plan())  # type: ignore[arg-type]
        for change in sorted(
            result.changes, key=lambda c: c.kind == firewall.ORDER_KIND
        ):
            firewall.apply(client, change, context)  # type: ignore[arg-type]
        return result

    def order(self, client: FakeClient, pair: tuple[str, str]) -> list[str]:
        return [
            p["name"].rsplit(" ", 1)[0] if not p.get("predefined") else "*"
            for p in sorted(client.rows(firewall.RESOURCE), key=lambda p: p["index"])
            if (p["source"]["zone_id"], p["destination"]["zone_id"]) == pair
        ]

    def test_converges(self) -> None:
        client = self.make_client()
        rules = [
            raw(destination="10.2.11.8", dstport=80, protocol="tcp", comment="web")
        ]
        first = self.run_plan(client, rules)
        self.assertEqual(first.count(sync.CREATE), 10)
        self.assertEqual(first.count(sync.DELETE), 1)
        names = {p["name"] for p in client.rows(firewall.RESOURCE)}
        self.assertIn("Allow All", names)
        self.assertIn("from a port forward", names)
        self.assertNotIn("made in the UI", names)

        self.assertEqual(
            self.order(client, ("zi", "zi")),
            ["icmp", "icmpv6", "web", "cghmn", "default reject", "from a port", "*"],
        )
        self.assertEqual(len(self.order(client, ("zi", "ze"))), 2)
        self.assertEqual(len(self.order(client, ("zi", "zv"))), 5)

        second, _ = firewall.plan(client, rules, plans.plan())  # type: ignore[arg-type]
        self.assertEqual(second.changes, [])

    def test_changed_rule_replaced_and_reordered(self) -> None:
        client = self.make_client()
        self.run_plan(
            client,
            [raw(destination="10.2.11.8", dstport=80, protocol="tcp", comment="web")],
        )
        result = self.run_plan(
            client,
            [raw(destination="10.2.11.8", dstport=8080, protocol="tcp", comment="web")],
        )
        self.assertEqual(
            sorted((c.action, c.kind) for c in result.changes),
            [
                (sync.CREATE, "firewall"),
                (sync.DELETE, "firewall"),
                (sync.UPDATE, "firewall order"),
            ],
        )
        self.assertEqual(self.order(client, ("zi", "zi"))[2], "web")


if __name__ == "__main__":
    unittest.main()
