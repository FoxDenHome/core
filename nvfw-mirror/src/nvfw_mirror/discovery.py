"""Turning a card's firmware page into a set of firmware URLs.

Older/EOL cards list firmware directly in the static HTML, so a regex over
the page is enough. Current-generation cards (ConnectX-4 and later,
BlueField, current switches, ...) instead embed an iframe onto an
Azure-hosted download wizard, which reveals download links only after a
version -> OPN -> PSID AJAX cascade against its helper.php endpoint. Wherever
that widget shows up, its cascade is crawled directly rather than driven
through the UI.
"""

from __future__ import annotations

import asyncio
import json
import re
from pathlib import Path
from typing import Any, Final
from urllib.parse import urljoin

import httpx

from nvfw_mirror.constants import INDEX_URL, log
from nvfw_mirror.urls import FileHashes, extract_urls, looks_like_firmware, prefer_https

_CARD_LINK_RE: Final = re.compile(
    r'href="(?P<href>/support/firmware/(?P<slug>[a-z0-9_-]+)/?)"[^>]*>\s*(?P<label>[^<]{1,80}?)\s*<',
    re.IGNORECASE,
)

#: Slugs that match the card-link pattern but aren't per-card firmware pages:
#: navigation entries and tool/identification landing pages that carry no
#: firmware and only produce log spam if crawled.
_NON_CARD_SLUGS: Final = frozenset(
    {"firmware-downloads", "firmware-tools", "mlxup-mft", "identification"}
)

#: The current-generation cards (ConnectX-4 and later, BlueField, current
#: switches, ...) don't list firmware in the page DOM at all: the page embeds
#: an iframe onto this Azure-hosted wizard, which reveals download links only
#: after a version -> OPN -> PSID click cascade against its helper.php AJAX
#: endpoint. Older/EOL cards render a plain static table instead and need
#: none of this.
_DOWNLOADER_WIDGET_RE: Final = re.compile(
    r"https://downloaders\.azurewebsites\.net/downloaders/[^/\s\"'<>]+/downloader\d*\.html",
    re.IGNORECASE,
)


async def discover_card_pages(client: httpx.AsyncClient) -> dict[str, str]:
    """Map card slug -> absolute page URL, scraped from the firmware index."""
    response = await client.get(INDEX_URL)
    response.raise_for_status()
    pages: dict[str, str] = {}
    for match in _CARD_LINK_RE.finditer(response.text):
        slug = match.group("slug").lower()
        if slug in _NON_CARD_SLUGS:
            continue
        pages[slug] = urljoin(INDEX_URL, match.group("href"))
    return pages


async def _widget_call(
    client: httpx.AsyncClient, base_url: str, action: str, /, **params: str
) -> Any:  # noqa: ANN401 -- arbitrary decoded JSON from an external, untyped API
    """POST one AJAX action against a downloader widget's helper.php."""
    for attempt in range(1, 3 + 1):
        try:
            response = await client.post(
                f"{base_url}helper.php",
                data={"action": action, **params},
                headers={"Referer": base_url},
            )
            response.raise_for_status()
            return response.json()
        except (httpx.HTTPError, json.JSONDecodeError):
            if attempt == 3:
                return None
            await asyncio.sleep(1.5 * attempt)
    return None


async def harvest_downloader_widget(
    client: httpx.AsyncClient, widget_url: str, *, concurrency: int = 8
) -> dict[str, FileHashes]:
    """Walk a version -> OPN -> PSID cascade to pull every file/doc URL out.

    The widget only reveals its download links behind a chain of AJAX calls
    that, in the browser, are triggered by clicking through each column. The
    same calls can be made directly, which is both far faster and immune to
    however the click-through UI happens to be wired up.

    Each file entry carries ``md5sum`` / ``sha`` fields; those are returned
    alongside their URL so downloads can be checksum-verified. Doc URLs (and
    files with no usable checksum) map to an empty :class:`FileHashes`.
    """
    base = widget_url[: widget_url.rfind("/") + 1]
    urls: dict[str, FileHashes] = {}
    semaphore = asyncio.Semaphore(concurrency)

    def record(url: str, hashes: FileHashes) -> None:
        urls[url] = hashes.or_(urls.get(url, FileHashes()))

    async def call(action: str, /, **params: str) -> Any:  # noqa: ANN401
        async with semaphore:
            return await _widget_call(client, base, action, **params)

    async def handle_os(version: str, distro: str, psid: str) -> None:
        info = await call("get_download_info", version=version, distro=distro, os=psid, arch="x64")
        if not isinstance(info, dict):
            return
        for item in info.get("files") or ():
            # helper.php occasionally appends a stray newline to the URL.
            if isinstance(item, dict) and (url := (item.get("url") or "").strip()):
                record(url, FileHashes.parse(md5=item.get("md5sum"), sha256=item.get("sha")))
        for item in info.get("docs") or ():
            if isinstance(item, dict) and (url := (item.get("url") or "").strip()):
                record(url, FileHashes())

    async def handle_distro(version: str, distro: str) -> None:
        oses = await call("get_oses", version=version, distro=distro)
        for psid in oses or ():
            await handle_os(version, distro, psid)

    async def handle_version(version: str) -> None:
        distros = await call("get_distros", version=version)
        await asyncio.gather(*(handle_distro(version, d) for d in distros or ()))

    versions_json = await call("get_versions")
    versions = (versions_json or {}).get("versions") or ()
    await asyncio.gather(*(handle_version(v) for v in versions))
    return urls


async def harvest(
    client: httpx.AsyncClient,
    page_url: str,
    *,
    raw_dump: Path | None = None,
) -> dict[str, FileHashes]:
    """Fetch a card page and return every firmware URL reachable from it.

    The value for each URL holds whatever checksums the downloader widget
    published for it; URLs found only in static page HTML map to an empty
    :class:`FileHashes`.
    """
    response = await client.get(page_url)
    response.raise_for_status()
    html = response.text

    if raw_dump is not None:
        raw_dump.mkdir(parents=True, exist_ok=True)
        (raw_dump / "page.html").write_text(html)

    harvested: dict[str, FileHashes] = dict.fromkeys(
        extract_urls(html, base=page_url), FileHashes()
    )

    widget_urls = {m.group(0) for u in harvested for m in [_DOWNLOADER_WIDGET_RE.search(u)] if m}
    for widget_url in widget_urls:
        log.debug("crawling downloader widget %s", widget_url)
        widget_hits = await harvest_downloader_widget(client, widget_url)
        log.debug("%s: %d URL(s) from widget", widget_url, len(widget_hits))
        for url, hashes in widget_hits.items():
            harvested[url] = hashes.or_(harvested.get(url, FileHashes()))

    firmware: dict[str, FileHashes] = {}
    for url, hashes in harvested.items():
        if looks_like_firmware(url):
            key = prefer_https(url)
            firmware[key] = hashes.or_(firmware.get(key, FileHashes()))
    return firmware
