"""Tests for turning a card page into firmware URLs, network mocked via httpx.MockTransport."""

from __future__ import annotations

import asyncio
from collections.abc import Callable
from pathlib import Path

import httpx
import pytest

from nvfw_mirror.discovery import (
    _widget_call,
    discover_card_pages,
    harvest,
    harvest_downloader_widget,
)
from nvfw_mirror.urls import FileHashes

_MD5 = "d41d8cd98f00b204e9800998ecf8427e"
_SHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

Handler = Callable[[httpx.Request], httpx.Response]
ClientFactory = Callable[[Handler], httpx.AsyncClient]


async def _instant_sleep(_seconds: float) -> None:
    """Stand in for asyncio.sleep so retry-backoff tests don't actually wait."""


INDEX_HTML = """
<html><body>
<a href="/support/firmware/connectx6dx">ConnectX-6 Dx</a>
<a href="/support/firmware/switchib/">SwitchIB</a>
<a href="/support/firmware/firmware-downloads">Firmware Downloads</a>
<a href="/support/firmware/firmware-tools">Firmware Tools</a>
<a href="/support/firmware/mlxup-mft">mlxup / MFT</a>
<a href="/support/firmware/identification">Adapter Identification</a>
</body></html>
"""


class TestDiscoverCardPages:
    async def test_maps_slug_to_absolute_url(self, make_client: ClientFactory) -> None:
        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, text=INDEX_HTML)

        async with make_client(handler) as client:
            pages = await discover_card_pages(client)

        assert pages["connectx6dx"] == "https://network.nvidia.com/support/firmware/connectx6dx"
        assert pages["switchib"] == "https://network.nvidia.com/support/firmware/switchib/"

    async def test_excludes_navigation_pseudo_cards(self, make_client: ClientFactory) -> None:
        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, text=INDEX_HTML)

        async with make_client(handler) as client:
            pages = await discover_card_pages(client)

        assert "firmware-downloads" not in pages
        assert "firmware-tools" not in pages
        assert "mlxup-mft" not in pages
        assert "identification" not in pages


class TestHarvestStaticTable:
    async def test_finds_firmware_link_and_ignores_docs(self, make_client: ClientFactory) -> None:
        page_url = "https://network.nvidia.com/support/firmware/connectx2ib"
        fw_url = "https://www.mellanox.com/downloads/firmware/fw-ConnectX2-rel-2_9_1000-X.bin.zip"
        html = f"""
        <html><body>
        <a href="{fw_url}">firmware</a>
        <a href="https://www.mellanox.com/downloads/firmware/release-notes.pdf">notes</a>
        </body></html>
        """

        def handler(request: httpx.Request) -> httpx.Response:
            assert str(request.url) == page_url
            return httpx.Response(200, text=html)

        async with make_client(handler) as client:
            found = await harvest(client, page_url)

        assert found.keys() == {fw_url}

    async def test_merges_http_and_https_variants_of_the_same_file(
        self, make_client: ClientFactory
    ) -> None:
        page_url = "https://network.nvidia.com/support/firmware/connectx2ib"
        name = "fw-ConnectX2-rel-2_9_1000-X.bin.zip"
        html = f"""
        <html><body>
        <a href="http://www.mellanox.com/downloads/firmware/{name}">a</a>
        <a href="https://www.mellanox.com/downloads/firmware/{name}">b</a>
        </body></html>
        """

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, text=html)

        async with make_client(handler) as client:
            found = await harvest(client, page_url)

        assert found.keys() == {f"https://www.mellanox.com/downloads/firmware/{name}"}

    async def test_writes_raw_dump_when_requested(
        self, make_client: ClientFactory, tmp_path: Path
    ) -> None:
        page_url = "https://network.nvidia.com/support/firmware/connectx2ib"

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, text="<html>hi</html>")

        async with make_client(handler) as client:
            await harvest(client, page_url, raw_dump=tmp_path)

        assert (tmp_path / "page.html").read_text() == "<html>hi</html>"


class TestHarvestDownloaderWidget:
    def _widget_handler(self, base: str, fw_url: str, doc_url: str) -> Handler:
        def handler(request: httpx.Request) -> httpx.Response:
            if request.method != "POST" or str(request.url) != f"{base}helper.php":
                return httpx.Response(404)
            params = dict(httpx.QueryParams(request.content.decode()))
            action = params.get("action")
            if action == "get_versions":
                return httpx.Response(
                    200, json={"versions": ["1.0.0"], "ga": ["1.0.0"], "latest": "1.0.0"}
                )
            if action == "get_distros":
                return httpx.Response(200, json=["MCX000000-ABC"])
            if action == "get_oses":
                return httpx.Response(200, json=["MT_0000000001"])
            if action == "get_download_info":
                return httpx.Response(
                    200,
                    json={
                        "files": [
                            {"file": "fw.bin.zip", "url": fw_url, "md5sum": _MD5, "sha": _SHA256}
                        ],
                        "docs": [{"desc": "Release Notes", "url": doc_url}],
                    },
                )
            return httpx.Response(400)

        return handler

    async def test_walks_the_full_cascade_and_collects_file_urls_with_checksums(
        self, make_client: ClientFactory
    ) -> None:
        base = "https://downloaders.azurewebsites.net/downloaders/x_downloader/"
        fw_url = (
            "https://www.mellanox.com/downloads/firmware/fw-Test-rel-1_0_0-MCX000000-ABC.bin.zip"
        )
        doc_url = "https://networking-docs.nvidia.com/x/1.0.0"
        handler = self._widget_handler(base, fw_url, doc_url)

        async with make_client(handler) as client:
            urls = await harvest_downloader_widget(client, f"{base}downloader.html")

        # Both the firmware file and the doc link come back -- filtering to
        # only the firmware-looking ones is harvest()'s job, not this one's.
        assert urls.keys() == {fw_url, doc_url}
        assert urls[fw_url] == FileHashes(md5=_MD5, sha256=_SHA256)
        assert urls[doc_url] == FileHashes()

    async def test_via_harvest_only_firmware_url_survives_the_looks_like_firmware_filter(
        self, make_client: ClientFactory
    ) -> None:
        base = "https://downloaders.azurewebsites.net/downloaders/x_downloader/"
        fw_url = (
            "https://www.mellanox.com/downloads/firmware/fw-Test-rel-1_0_0-MCX000000-ABC.bin.zip"
        )
        doc_url = "https://networking-docs.nvidia.com/x/1.0.0"
        widget_handler = self._widget_handler(base, fw_url, doc_url)
        page_url = "https://network.nvidia.com/support/firmware/x"
        page_html = f'<html><body><iframe src="{base}downloader2.html"></iframe></body></html>'

        def handler(request: httpx.Request) -> httpx.Response:
            if request.method == "GET" and str(request.url) == page_url:
                return httpx.Response(200, text=page_html)
            return widget_handler(request)

        async with make_client(handler) as client:
            found = await harvest(client, page_url)

        assert found.keys() == {fw_url}
        assert found[fw_url] == FileHashes(md5=_MD5, sha256=_SHA256)

    async def test_trailing_newline_in_a_widget_url_is_stripped(
        self, make_client: ClientFactory
    ) -> None:
        base = "https://downloaders.azurewebsites.net/downloaders/x_downloader/"
        clean = "http://www.mellanox.com/downloads/firmware/fw-Test-rel-1_0_0-X.bin.zip"

        def handler(request: httpx.Request) -> httpx.Response:
            params = dict(httpx.QueryParams(request.content.decode()))
            action = params.get("action")
            if action == "get_versions":
                return httpx.Response(200, json={"versions": ["1.0.0"]})
            if action == "get_distros":
                return httpx.Response(200, json=["OPN"])
            if action == "get_oses":
                return httpx.Response(200, json=["MT_0000000001"])
            if action == "get_download_info":
                return httpx.Response(200, json={"files": [{"file": "fw", "url": clean + "\n"}]})
            return httpx.Response(400)

        async with make_client(handler) as client:
            urls = await harvest_downloader_widget(client, f"{base}downloader.html")

        assert urls.keys() == {clean}

    async def test_missing_or_malformed_download_info_is_ignored(
        self, make_client: ClientFactory
    ) -> None:
        base = "https://downloaders.azurewebsites.net/downloaders/x_downloader/"

        def handler(request: httpx.Request) -> httpx.Response:
            params = dict(httpx.QueryParams(request.content.decode()))
            action = params.get("action")
            if action == "get_versions":
                return httpx.Response(200, json={"versions": ["1.0.0"]})
            if action == "get_distros":
                return httpx.Response(200, json=["OPN"])
            if action == "get_oses":
                return httpx.Response(200, json=["MT_0000000001"])
            if action == "get_download_info":
                return httpx.Response(200, json="not-a-dict")
            return httpx.Response(400)

        async with make_client(handler) as client:
            urls = await harvest_downloader_widget(client, f"{base}downloader.html")

        assert urls == {}


class TestWidgetCallRetries:
    async def test_retries_transient_failures_and_eventually_succeeds(
        self, make_client: ClientFactory, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        monkeypatch.setattr(asyncio, "sleep", _instant_sleep)
        attempts = {"n": 0}

        def handler(request: httpx.Request) -> httpx.Response:
            attempts["n"] += 1
            if attempts["n"] < 3:
                return httpx.Response(500)
            return httpx.Response(200, json={"ok": True})

        async with make_client(handler) as client:
            result = await _widget_call(client, "https://x/base/", "get_versions")

        assert result == {"ok": True}
        assert attempts["n"] == 3

    async def test_gives_up_after_exhausting_attempts(
        self, make_client: ClientFactory, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        monkeypatch.setattr(asyncio, "sleep", _instant_sleep)

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(500)

        async with make_client(handler) as client:
            result = await _widget_call(client, "https://x/base/", "get_versions")

        assert result is None
