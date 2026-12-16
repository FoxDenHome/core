"""Tests for downloading discovered firmware and card orchestration."""

from __future__ import annotations

import hashlib
from collections.abc import Callable
from pathlib import Path
from typing import ClassVar

import httpx
import pytest

from nvfw_mirror.mirror import (
    Outcome,
    fetch_one,
    mirror_card,
    resolve_cards,
    upstream_checksum_disagrees,
)
from nvfw_mirror.models import CardIndex, Record

Handler = Callable[[httpx.Request], httpx.Response]
ClientFactory = Callable[[Handler], httpx.AsyncClient]


async def _instant_sleep(_seconds: float) -> None:
    """Stand in for asyncio.sleep so retry-backoff paths don't actually wait."""


class TestResolveCards:
    CATALOGUE: ClassVar[dict[str, str]] = {
        "connectx6dx": "https://x/connectx6dx",
        "is3-is": "https://x/is3-is",
        "switchib": "https://x/switchib",
    }

    def test_empty_wanted_returns_full_catalogue(self) -> None:
        assert resolve_cards([], self.CATALOGUE) == self.CATALOGUE

    def test_exact_slug_match(self) -> None:
        assert resolve_cards(["connectx6dx"], self.CATALOGUE) == {
            "connectx6dx": "https://x/connectx6dx"
        }

    def test_human_name_resolves_via_normalisation(self) -> None:
        assert resolve_cards(["ConnectX-6 Dx"], self.CATALOGUE) == {
            "connectx6dx": "https://x/connectx6dx"
        }

    def test_dashed_slug_resolves_when_typed_verbatim(self) -> None:
        # Regression test: "is3-is" normalises to "is3is", which doesn't
        # equal the catalogue key "is3-is" unless both sides are folded
        # through the same normalisation before comparing.
        assert resolve_cards(["is3-is"], self.CATALOGUE) == {"is3-is": "https://x/is3-is"}

    def test_unknown_card_with_close_match_suggests_it(self) -> None:
        with pytest.raises(SystemExit, match="did you mean 'switchib'"):
            resolve_cards(["switchib2"], self.CATALOGUE)

    def test_unknown_card_without_close_match_raises_plainly(self) -> None:
        with pytest.raises(SystemExit, match="unknown card 'zzzzzzzz'"):
            resolve_cards(["zzzzzzzz"], self.CATALOGUE)


class TestFetchOne:
    async def test_downloads_and_records_metadata(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        content = b"firmware-bytes"

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(
                200, content=content, headers={"etag": '"abc"', "last-modified": "Mon, 01 Jan 2024"}
            )

        record = Record(url="https://x/fw.zip", path="fw.zip")
        async with make_client(handler) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=False)

        assert outcome is Outcome.WROTE
        target = tmp_path / "fw.zip"
        assert target.read_bytes() == content
        assert not target.with_name("fw.zip.part").exists()
        assert record.sha256 == hashlib.sha256(content).hexdigest()
        assert record.md5 == hashlib.md5(content).hexdigest()
        assert record.size == len(content)
        assert record.etag == '"abc"'
        assert record.last_modified == "Mon, 01 Jan 2024"

    async def test_keeps_a_download_whose_bytes_disagree_with_the_upstream_checksum(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        # NVIDIA publishes wrong checksums for some builds, so a mismatch
        # against upstream metadata must not throw the (real) firmware away.
        content = b"the actual firmware"

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, content=content)

        record = Record(url="https://x/fw.zip", path="fw.zip", expected_sha256="0" * 64)
        async with make_client(handler) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=False)

        assert outcome is Outcome.WROTE
        assert (tmp_path / "fw.zip").read_bytes() == content
        assert record.sha256 == hashlib.sha256(content).hexdigest()
        assert upstream_checksum_disagrees(record)

    async def test_skips_existing_verified_file_without_a_request(self, tmp_path: Path) -> None:
        target = tmp_path / "fw.zip"
        target.write_bytes(b"already here")
        record = Record(url="https://x/fw.zip", path="fw.zip", sha256="deadbeef")

        def handler(request: httpx.Request) -> httpx.Response:
            raise AssertionError("should not make a request when already present")

        async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=False)

        assert outcome is Outcome.SKIPPED

    async def test_verify_passes_a_matching_file_without_a_request(self, tmp_path: Path) -> None:
        content = b"good firmware"
        target = tmp_path / "fw.zip"
        target.write_bytes(content)
        record = Record(
            url="https://x/fw.zip",
            path="fw.zip",
            expected_sha256=hashlib.sha256(content).hexdigest(),
        )

        def handler(request: httpx.Request) -> httpx.Response:
            raise AssertionError("a matching file must not be re-fetched")

        async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=True)

        assert outcome is Outcome.VERIFIED
        assert record.md5 == hashlib.md5(content).hexdigest()

    async def test_verify_refetches_a_file_that_fails_its_checksum(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        good = b"the real firmware"
        target = tmp_path / "fw.zip"
        target.write_bytes(b"corrupted on disk")

        seen_headers: dict[str, str] = {}

        def handler(request: httpx.Request) -> httpx.Response:
            seen_headers.update(request.headers)
            return httpx.Response(200, content=good)

        record = Record(
            url="https://x/fw.zip",
            path="fw.zip",
            etag='"stale"',
            expected_sha256=hashlib.sha256(good).hexdigest(),
        )
        async with make_client(handler) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=True)

        assert outcome is Outcome.WROTE
        assert target.read_bytes() == good
        # A heal must fetch real bytes, not send a revalidation that could 304.
        assert "if-none-match" not in seen_headers

    async def test_verify_reports_a_file_it_cannot_heal(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        target = tmp_path / "fw.zip"
        target.write_bytes(b"corrupted on disk")
        record = Record(url="https://x/fw.zip", path="fw.zip", expected_sha256="0" * 64)

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(404)

        async with make_client(handler) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=True, attempts=1)

        assert outcome is Outcome.CORRUPT

    async def test_conditional_request_sends_etag_and_304_is_a_noop(self, tmp_path: Path) -> None:
        target = tmp_path / "fw.zip"
        target.write_bytes(b"already here")
        # No recorded sha256 -> not skipped outright, so the conditional GET runs.
        record = Record(url="https://x/fw.zip", path="fw.zip", etag='"abc"')
        seen_headers: dict[str, str] = {}

        def handler(request: httpx.Request) -> httpx.Response:
            seen_headers.update(request.headers)
            return httpx.Response(304)

        async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=False)

        assert outcome is Outcome.UNCHANGED
        assert seen_headers.get("if-none-match") == '"abc"'
        assert target.read_bytes() == b"already here"

    async def test_gives_up_after_exhausting_attempts(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(500)

        record = Record(url="https://x/fw.zip", path="fw.zip")
        async with make_client(handler) as client:
            outcome = await fetch_one(client, record, tmp_path, verify=False, attempts=1)

        assert outcome is Outcome.FAILED
        assert record.sha256 is None
        assert not (tmp_path / "fw.zip").exists()


class TestMirrorCard:
    async def test_discovers_downloads_and_persists_index(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        page_url = "https://network.nvidia.com/support/firmware/switchib"
        fw_url = "https://www.mellanox.com/downloads/firmware/fw-SwitchIB-rel-1_0_0-X.bin.zip"
        content = b"fake-firmware"
        page_html = f'<html><body><a href="{fw_url}">dl</a></body></html>'

        def handler(request: httpx.Request) -> httpx.Response:
            if str(request.url) == page_url:
                return httpx.Response(200, text=page_html)
            if str(request.url) == fw_url:
                return httpx.Response(200, content=content)
            return httpx.Response(404)

        async with make_client(handler) as client:
            await mirror_card(
                client, "switchib", page_url, tmp_path, concurrency=2, verify=False, raw_dump=False
            )

        index_path = tmp_path / "cards" / "switchib" / "index.json"
        assert index_path.exists()
        index = CardIndex.load(index_path, "switchib", page_url)
        assert set(index.records) == {fw_url}
        downloaded_path = tmp_path / index.records[fw_url].path
        assert downloaded_path.read_bytes() == content

    async def test_verify_run_counts_damaged_files_it_cannot_repair(
        self, make_client: ClientFactory, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        monkeypatch.setattr("nvfw_mirror.mirror.asyncio.sleep", _instant_sleep)
        page_url = "https://network.nvidia.com/support/firmware/switchib"
        fw_url = "https://www.mellanox.com/downloads/firmware/fw-SwitchIB-rel-1_0_0-X.bin.zip"
        page_html = f'<html><body><a href="{fw_url}">dl</a></body></html>'

        # A previously mirrored file whose on-disk bytes no longer match the
        # digest we recorded for it, and upstream can no longer serve it.
        index = CardIndex(slug="switchib", page_url=page_url)
        record = Record(
            url=fw_url,
            path="files/fw.bin.zip",
            sha256=hashlib.sha256(b"the original bytes").hexdigest(),
        )
        index.records[fw_url] = record
        index_path = tmp_path / "cards" / "switchib" / "index.json"
        index.save(index_path)
        (tmp_path / record.path).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / record.path).write_bytes(b"rotted on disk")

        def handler(request: httpx.Request) -> httpx.Response:
            if str(request.url) == page_url:
                return httpx.Response(200, text=page_html)
            return httpx.Response(404)

        async with make_client(handler) as client:
            failures = await mirror_card(
                client, "switchib", page_url, tmp_path, concurrency=2, verify=True, raw_dump=False
            )

        assert failures == 1

    async def test_verify_accepts_a_file_matching_its_recorded_digest_despite_bad_upstream_metadata(
        self, tmp_path: Path
    ) -> None:
        page_url = "https://network.nvidia.com/support/firmware/switchib"
        fw_url = "https://www.mellanox.com/downloads/firmware/fw-SwitchIB-rel-1_0_0-X.bin.zip"
        content = b"the firmware we mirrored"

        index = CardIndex(slug="switchib", page_url=page_url)
        index.records[fw_url] = Record(
            url=fw_url,
            path="files/fw.bin.zip",
            sha256=hashlib.sha256(content).hexdigest(),
            expected_sha256="0" * 64,  # upstream's (wrong) published value
        )
        index_path = tmp_path / "cards" / "switchib" / "index.json"
        index.save(index_path)
        (tmp_path / "files").mkdir(parents=True)
        (tmp_path / "files/fw.bin.zip").write_bytes(content)

        def handler(request: httpx.Request) -> httpx.Response:
            if str(request.url) == page_url:
                return httpx.Response(200, text=f'<html><a href="{fw_url}">x</a></html>')
            raise AssertionError("a file matching its recorded digest must not be re-fetched")

        async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
            failures = await mirror_card(
                client, "switchib", page_url, tmp_path, concurrency=2, verify=True, raw_dump=False
            )

        assert failures == 0
