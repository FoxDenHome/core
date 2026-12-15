import unittest
from typing import Any

from unifisync import dns, sync

from tests.fakes import FakeClient


def rec(
    name: str, rtype: str, value: str, zone: str = "foxden.network", **kw: Any
) -> dict[str, Any]:
    fqdn = zone if name == "@" else f"{name}.{zone}"
    return {
        "name": name,
        "type": rtype,
        "value": value,
        "ttl": 3600,
        "fqdn": fqdn,
        "zone": zone,
        **kw,
    }


def dns_json(records: dict[str, list[dict[str, Any]]]) -> dict[str, Any]:
    return {"records": {"internal": records}}


class TestDesired(unittest.TestCase):
    def setUp(self) -> None:
        self.wanted, self.warnings = dns.desired(
            dns_json(
                {
                    "foxden.network": [
                        rec("host", "A", "10.2.0.5"),
                        rec("host", "AAAA", "fd2c:f4cb:63be:2::5"),
                        rec("alias", "ALIAS", "host.foxden.network."),
                        rec("dangling", "ALIAS", "elsewhere.example."),
                        rec("www", "CNAME", "host.foxden.network."),
                        rec("@", "MX", "mail.foxden.network.", priority=10),
                        rec("@", "TXT", "v=spf1 -all"),
                        rec(
                            "_ldap._tcp",
                            "SRV",
                            "host.foxden.network.",
                            port=636,
                            priority=0,
                            weight=5,
                        ),
                        rec("@", "NS", "ns1.doridian.net."),
                        rec("host", "SSHFP", "1 2 abc"),
                    ],
                    "zoofaeth.de": [rec("@", "A", "1.2.3.4", zone="zoofaeth.de")],
                }
            )
        )
        self.by_type: dict[str, list[dict[str, Any]]] = {}
        for body in self.wanted.values():
            self.by_type.setdefault(body["record_type"], []).append(body)

    def test_alias_flattened(self) -> None:
        domains = {b["key"]: b for b in self.by_type["A"]}
        self.assertEqual(domains["alias.foxden.network"]["value"], "10.2.0.5")
        self.assertEqual(domains["alias.foxden.network"]["ttl"], 3600)
        self.assertIn("alias.foxden.network", {b["key"] for b in self.by_type["AAAA"]})

    def test_alias_without_target_is_cname(self) -> None:
        cnames = {b["key"]: b["value"] for b in self.by_type["CNAME"]}
        self.assertEqual(cnames["dangling.foxden.network"], "elsewhere.example")
        self.assertEqual(cnames["www.foxden.network"], "host.foxden.network")

    def test_srv(self) -> None:
        (srv,) = self.by_type["SRV"]
        self.assertEqual(
            srv,
            {
                "enabled": True,
                "record_type": "SRV",
                "key": "_ldap._tcp.foxden.network",
                "value": "host.foxden.network",
                "port": 636,
                "priority": 0,
                "weight": 5,
            },
        )

    def test_mx_txt(self) -> None:
        (mx,) = self.by_type["MX"]
        self.assertEqual(
            (mx["key"], mx["value"], mx["priority"]),
            ("foxden.network", "mail.foxden.network", 10),
        )
        self.assertNotIn("ttl", mx)
        (txt,) = self.by_type["TXT"]
        self.assertEqual(txt["value"], "v=spf1 -all")

    def test_excluded_and_ignored(self) -> None:
        self.assertNotIn("zoofaeth.de", {b["key"] for b in self.wanted.values()})
        self.assertNotIn("SSHFP", self.by_type)
        self.assertNotIn("ns1.doridian.net", {b["value"] for b in self.by_type["NS"]})
        self.assertTrue(any("NS records" in w for w in self.warnings))

    def test_forwarders(self) -> None:
        forwards: dict[str, list[str]] = {}
        for b in self.by_type["NS"]:
            forwards.setdefault(b["key"], []).append(b["value"])
        self.assertEqual(
            sorted(forwards["zattoo.com"]), ["169.55.51.86", "54.187.61.200"]
        )
        self.assertEqual(forwards["cghmn"], ["100.64.12.1"])


class TestPlan(unittest.TestCase):
    def test_converges_and_prunes(self) -> None:
        client = FakeClient()
        for name, value, ttl in (
            ("old.foxden.network", "10.0.0.1", 60),
            ("host.foxden.network", "10.2.0.5", 60),
        ):
            client.add(
                dns.RESOURCE,
                {
                    "record_type": "A",
                    "key": name,
                    "value": value,
                    "ttl": ttl,
                    "enabled": True,
                },
            )
        data = dns_json({"foxden.network": [rec("host", "A", "10.2.0.5")]})
        result = dns.plan(client, data)  # type: ignore[arg-type]
        self.assertEqual(result.count(sync.UPDATE), 1)  # the TTL
        self.assertEqual(result.count(sync.DELETE), 1)  # old
        for change in result.changes:
            dns.apply(client, change)  # type: ignore[arg-type]
        self.assertEqual(dns.plan(client, data).changes, [])  # type: ignore[arg-type]
        names = {r["key"] for r in client.rows(dns.RESOURCE)}
        self.assertIn("host.foxden.network", names)
        self.assertNotIn("old.foxden.network", names)

    def test_wildcard_cname_flattened(self) -> None:
        # The console takes *.<name> only on A and AAAA records
        wanted, warnings = dns.desired(
            dns_json(
                {
                    "f0x.es": [
                        rec("tunnel", "A", "10.2.11.43", zone="f0x.es"),
                        rec("tunnel", "AAAA", "fd2c:f4cb:63be:2::b2b", zone="f0x.es"),
                        rec("*.tunnel", "CNAME", "tunnel.f0x.es.", zone="f0x.es"),
                        rec("*.blocked", "A", "0.0.0.0", zone="f0x.es"),
                    ]
                }
            )
        )
        wild = {
            (b["record_type"], b["value"])
            for b in wanted.values()
            if b["key"] == "*.tunnel.f0x.es"
        }
        self.assertEqual(wild, {("A", "10.2.11.43"), ("AAAA", "fd2c:f4cb:63be:2::b2b")})
        self.assertIn("A *.blocked.f0x.es 0.0.0.0", wanted)
        self.assertEqual(warnings, [])

    def test_wildcard_without_local_target_skipped(self) -> None:
        client = FakeClient()
        data = dns_json(
            {
                "f0x.es": [
                    rec("*.tunnel", "CNAME", "elsewhere.example.", zone="f0x.es"),
                    rec("*.tunnel", "TXT", "hi", zone="f0x.es"),
                ]
            }
        )
        result = dns.plan(client, data)  # type: ignore[arg-type]
        self.assertFalse(
            [c for c in result.changes if c.body and c.body["key"].startswith("*.")]
        )
        self.assertEqual(
            sum("*.tunnel.f0x.es" in w for w in result.warnings), 2, result.warnings
        )


if __name__ == "__main__":
    unittest.main()


class TestFamilyLeaks(unittest.TestCase):
    def test_warns_about_family_public_dns_answers(self) -> None:
        records = {
            "foxden.network": [
                rec("leaky", "A", "10.2.12.2"),
                rec("both", "A", "10.2.0.5"),
                rec("both", "AAAA", "fd2c:f4cb:63be:2::5"),
                rec("v4only", "A", "10.2.0.6"),
            ]
        }
        external = {
            "foxden.network": [
                rec("leaky", "CNAME", "wan.foxden.network."),
                rec("both", "CNAME", "wan.foxden.network."),
                rec("v4only", "A", "1.2.3.4"),
            ]
        }
        _, warnings = dns.desired(
            {"records": {"internal": records, "external": external}}
        )
        leaks = [w for w in warnings if "no local" in w]
        self.assertEqual(len(leaks), 1, leaks)
        self.assertIn("leaky.foxden.network has no local AAAA", leaks[0])
