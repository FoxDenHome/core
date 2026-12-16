"""Tests for argument parsing and the --list-cards entry path."""

from __future__ import annotations

import argparse
from pathlib import Path

import pytest

from nvfw_mirror import cli


class TestParseDuration:
    @pytest.mark.parametrize(
        ("spec", "seconds"),
        [
            ("30", 30.0),
            ("30s", 30.0),
            ("15m", 900.0),
            ("6h", 21600.0),
            ("2d", 172800.0),
            ("1.5h", 5400.0),
        ],
    )
    def test_parses_supported_units(self, spec: str, seconds: float) -> None:
        assert cli.parse_duration(spec) == seconds

    def test_rejects_invalid_spec(self) -> None:
        with pytest.raises(argparse.ArgumentTypeError):
            cli.parse_duration("not-a-duration")


class TestBuildParser:
    def test_defaults(self) -> None:
        args = cli.build_parser().parse_args([])
        assert args.root == Path("./nvidia-firmware")
        assert args.card == []
        assert args.interval is None
        assert args.concurrency == 4
        assert args.verify is False
        assert args.raw_dump is False
        assert args.list_cards is False
        assert args.log_level == "INFO"

    def test_card_is_repeatable(self) -> None:
        args = cli.build_parser().parse_args(["--card", "connectx6dx", "--card", "switchib"])
        assert args.card == ["connectx6dx", "switchib"]

    def test_interval_goes_through_parse_duration(self) -> None:
        args = cli.build_parser().parse_args(["--interval", "6h"])
        assert args.interval == 21600.0

    def test_rejects_unknown_log_level(self) -> None:
        with pytest.raises(SystemExit):
            cli.build_parser().parse_args(["--log-level", "TRACE"])


class TestAmainExitCode:
    async def test_verify_failures_make_a_single_pass_exit_nonzero(
        self, monkeypatch: pytest.MonkeyPatch, tmp_path: Path
    ) -> None:
        async def fake_run_once(*_args: object, **_kwargs: object) -> int:
            return 3

        monkeypatch.setattr(cli, "run_once", fake_run_once)

        exit_code = await cli.amain(["--root", str(tmp_path), "--verify"])

        assert exit_code == 1

    async def test_clean_pass_exits_zero(
        self, monkeypatch: pytest.MonkeyPatch, tmp_path: Path
    ) -> None:
        async def fake_run_once(*_args: object, **_kwargs: object) -> int:
            return 0

        monkeypatch.setattr(cli, "run_once", fake_run_once)

        exit_code = await cli.amain(["--root", str(tmp_path)])

        assert exit_code == 0


class TestAmainListCards:
    async def test_prints_sorted_catalogue_and_exits_zero(
        self, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
    ) -> None:
        async def fake_discover(client: object) -> dict[str, str]:
            return {"switchib": "https://x/switchib", "connectx6dx": "https://x/connectx6dx"}

        monkeypatch.setattr(cli, "discover_card_pages", fake_discover)

        exit_code = await cli.amain(["--list-cards"])

        assert exit_code == 0
        out = capsys.readouterr().out
        assert out.index("connectx6dx") < out.index("switchib")
