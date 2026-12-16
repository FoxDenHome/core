"""Downloading discovered firmware and keeping each card's index up to date."""

from __future__ import annotations

import asyncio
import difflib
import enum
import hashlib
import random
from collections.abc import Sequence
from pathlib import Path

import httpx

from nvfw_mirror.constants import USER_AGENT, log
from nvfw_mirror.discovery import discover_card_pages, harvest
from nvfw_mirror.models import CardIndex, Record
from nvfw_mirror.urls import normalise_card_name

_NET_CHUNK = 1 << 16
_DISK_CHUNK = 1 << 20


class Outcome(enum.Enum):
    """What became of one record during a mirror pass."""

    SKIPPED = enum.auto()  #: already present, not re-checked
    VERIFIED = enum.auto()  #: present and still matches the digest we recorded for it
    UNCHANGED = enum.auto()  #: server answered 304 Not Modified
    WROTE = enum.auto()  #: bytes downloaded
    FAILED = enum.auto()  #: gave up after network errors
    CORRUPT = enum.auto()  #: on-disk copy lost its recorded digest and could not be re-fetched


def _digest_file(path: Path) -> tuple[str, str]:
    """``(md5, sha256)`` hex digests of a file, read in chunks."""
    md5 = hashlib.md5(usedforsecurity=False)
    sha256 = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(_DISK_CHUNK), b""):
            md5.update(chunk)
            sha256.update(chunk)
    return md5.hexdigest(), sha256.hexdigest()


def _digest_mismatch(
    md5: str, sha256: str, *, want_md5: str | None, want_sha256: str | None
) -> str | None:
    """Describe the first disagreement with a wanted digest, or ``None`` if all clear."""
    if want_sha256 and sha256 != want_sha256:
        return f"sha256 {sha256} != expected {want_sha256}"
    if want_md5 and md5 != want_md5:
        return f"md5 {md5} != expected {want_md5}"
    return None


def upstream_checksum_disagrees(record: Record) -> bool:
    """True when the bytes we mirrored don't match the checksum upstream published.

    NVIDIA's downloader ``helper.php`` ships an ``md5sum`` / ``sha`` for every
    file, but for a minority of builds those values are wrong (they look shifted
    by one within a version group). The mismatch is against upstream's own
    metadata, not evidence our copy is bad, so such files are kept and merely
    counted -- see :func:`mirror_card`.
    """
    return bool(
        (record.sha256 and record.expected_sha256 and record.sha256 != record.expected_sha256)
        or (record.md5 and record.expected_md5 and record.md5 != record.expected_md5)
    )


async def _verify_present(target: Path, record: Record) -> str | None:
    """Re-hash a file already on disk against the digest we recorded for it.

    The check is against the *observed* digest -- what the bytes hashed to when
    we mirrored them -- which reliably catches on-disk corruption. Upstream's
    published checksum is deliberately not used here because it is sometimes
    wrong (see :func:`upstream_checksum_disagrees`). Returns a complaint on
    mismatch, else ``None``, backfilling digests for pre-tracking records.
    """
    md5, sha256 = await asyncio.to_thread(_digest_file, target)
    want_sha256 = record.sha256 or record.expected_sha256
    want_md5 = record.md5 or record.expected_md5
    mismatch = _digest_mismatch(md5, sha256, want_md5=want_md5, want_sha256=want_sha256)
    if mismatch is None:
        record.sha256 = record.sha256 or sha256
        record.md5 = record.md5 or md5
        if not want_sha256 and not want_md5:
            log.debug("%s: present but no recorded digest to verify against", target.name)
    return mismatch


async def fetch_one(
    client: httpx.AsyncClient,
    record: Record,
    root: Path,
    *,
    verify: bool,
    attempts: int = 4,
) -> Outcome:
    """Download ``record`` if needed; in verify mode, re-check what is already there.

    Without ``verify`` an already-present, previously hashed file is left
    alone. With ``verify`` its bytes are re-hashed against the digest we
    recorded for it and, only if that fails, the file is re-fetched.

    A download whose bytes disagree with the checksum upstream *published* is
    kept regardless: NVIDIA's published checksums are wrong for some builds, so
    the mismatch is logged and counted, not treated as a bad transfer.
    """
    target = root / record.path
    healing = False

    if target.exists():
        if verify:
            mismatch = await _verify_present(target, record)
            if mismatch is None:
                log.debug("verified %s", target.name)
                return Outcome.VERIFIED
            log.warning("%s: on-disk copy %s -- re-fetching", record.url, mismatch)
            healing = True
        elif record.sha256:
            return Outcome.SKIPPED

    headers: dict[str, str] = {}
    if target.exists() and not healing:
        if record.etag:
            headers["If-None-Match"] = record.etag
        elif record.last_modified:
            headers["If-Modified-Since"] = record.last_modified

    for attempt in range(1, attempts + 1):
        try:
            async with client.stream("GET", record.url, headers=headers) as response:
                if response.status_code == 304:
                    if not healing:
                        log.debug("unchanged %s", record.url)
                        return Outcome.UNCHANGED
                    log.error("%s: 304 to an unconditional GET; cannot re-fetch", record.url)
                    return Outcome.CORRUPT
                response.raise_for_status()

                target.parent.mkdir(parents=True, exist_ok=True)
                partial = target.with_name(target.name + ".part")
                sha256 = hashlib.sha256()
                md5 = hashlib.md5(usedforsecurity=False)
                size = 0
                with partial.open("wb") as fh:
                    async for chunk in response.aiter_bytes(_NET_CHUNK):
                        fh.write(chunk)
                        sha256.update(chunk)
                        md5.update(chunk)
                        size += len(chunk)

                partial.replace(target)
                record.sha256 = sha256.hexdigest()
                record.md5 = md5.hexdigest()
                record.size = size
                record.etag = response.headers.get("etag")
                record.last_modified = response.headers.get("last-modified")

                against_upstream = _digest_mismatch(
                    record.md5,
                    record.sha256,
                    want_md5=record.expected_md5,
                    want_sha256=record.expected_sha256,
                )
                if against_upstream is not None:
                    log.warning(
                        "%s: %s -- keeping file (upstream's published checksum is "
                        "unreliable for some builds)",
                        record.url,
                        against_upstream,
                    )
                log.info("mirrored %s (%.1f MiB)", target.name, size / 1048576)
                return Outcome.WROTE
        except httpx.InvalidURL as exc:
            log.warning("skipping malformed URL %r: %s", record.url, exc)
            return Outcome.CORRUPT if healing else Outcome.FAILED
        except (httpx.HTTPError, OSError) as exc:
            if attempt == attempts:
                log.warning("giving up on %s: %s", record.url, exc)
                return Outcome.CORRUPT if healing else Outcome.FAILED
            backoff = 2**attempt + random.uniform(0, 1)
            log.debug("retry %d/%d for %s in %.1fs", attempt, attempts, record.url, backoff)
            await asyncio.sleep(backoff)
    return Outcome.CORRUPT if healing else Outcome.FAILED


async def mirror_card(
    client: httpx.AsyncClient,
    slug: str,
    page_url: str,
    root: Path,
    *,
    concurrency: int,
    verify: bool,
    raw_dump: bool,
) -> int:
    """Mirror one card. Returns the count of files damaged on disk that could not be re-fetched."""
    log.info("scanning %s (%s)", slug, page_url)
    dump_dir = root / "cards" / slug / "raw" if raw_dump else None
    discovered = await harvest(client, page_url, raw_dump=dump_dir)
    log.info("%s: %d firmware URL(s) discovered", slug, len(discovered))
    if not discovered:
        log.warning(
            "%s: nothing found — re-run with --raw-dump --log-level DEBUG and inspect "
            "%s; the page structure or the downloader widget's helper.php contract "
            "may have changed",
            slug,
            root / "cards" / slug / "raw",
        )

    index_path = root / "cards" / slug / "index.json"
    index = CardIndex.load(index_path, slug, page_url)
    records = index.merge(discovered, root)

    semaphore = asyncio.Semaphore(concurrency)

    async def guarded(record: Record) -> Outcome:
        async with semaphore:
            return await fetch_one(client, record, root, verify=verify)

    results = await asyncio.gather(*(guarded(r) for r in records), return_exceptions=True)
    index.save(index_path)

    tally: dict[Outcome, int] = {}
    for result in results:
        if isinstance(result, BaseException):
            log.error("%s: task crashed: %r", slug, result)
            continue
        tally[result] = tally.get(result, 0) + 1

    log.info(
        "%s: %d file(s) tracked, %d newly mirrored, %d no longer listed upstream",
        slug,
        len(index.records),
        tally.get(Outcome.WROTE, 0),
        sum(1 for r in index.records.values() if not r.still_listed),
    )
    if verify:
        log.info(
            "%s: %d verified, %d re-fetched, %d unrepairable",
            slug,
            tally.get(Outcome.VERIFIED, 0),
            tally.get(Outcome.WROTE, 0),
            tally.get(Outcome.CORRUPT, 0),
        )
    disagreements = sum(1 for r in index.records.values() if upstream_checksum_disagrees(r))
    if disagreements:
        log.warning(
            "%s: %d mirrored file(s) whose upstream-published checksum does not match "
            "the bytes upstream serves (kept as-is; NVIDIA metadata bug)",
            slug,
            disagreements,
        )
    corrupt = tally.get(Outcome.CORRUPT, 0)
    if corrupt:
        log.error("%s: %d file(s) damaged on disk and unrepairable", slug, corrupt)
    return corrupt


async def run_once(
    cards: Sequence[str],
    root: Path,
    *,
    concurrency: int,
    verify: bool,
    raw_dump: bool,
) -> int:
    """Run one full pass over the requested cards. Returns the unrepairable-file count."""
    limits = httpx.Limits(max_connections=concurrency + 2)
    timeout = httpx.Timeout(30.0, read=300.0)
    async with httpx.AsyncClient(
        follow_redirects=True,
        headers={"User-Agent": USER_AGENT},
        limits=limits,
        timeout=timeout,
    ) as client:
        catalogue = await discover_card_pages(client)
        log.debug("catalogue: %s", sorted(catalogue))
        targets = resolve_cards(cards, catalogue)

        failures = 0
        for slug, page_url in targets.items():
            failures += await mirror_card(
                client,
                slug,
                page_url,
                root,
                concurrency=concurrency,
                verify=verify,
                raw_dump=raw_dump,
            )
        return failures


def resolve_cards(wanted: Sequence[str], catalogue: dict[str, str]) -> dict[str, str]:
    """Resolve human names or slugs against the scraped catalogue.

    Some slugs (``is3-is``, ``bridgex-gateway``) keep a dash that
    ``normalise_card_name`` strips from user input, so matching is done on
    both sides normalised the same way rather than against raw slugs.
    """
    if not wanted:
        return dict(catalogue)
    normalised = {normalise_card_name(slug): slug for slug in catalogue}
    resolved: dict[str, str] = {}
    for name in wanted:
        key = normalise_card_name(name)
        if slug := normalised.get(key):
            resolved[slug] = catalogue[slug]
            continue
        if suggestion := difflib.get_close_matches(key, normalised, n=1, cutoff=0.6):
            raise SystemExit(
                f"unknown card {name!r}; did you mean {normalised[suggestion[0]]!r}? "
                f"(use --list-cards to see all)"
            )
        raise SystemExit(f"unknown card {name!r} (use --list-cards to see all)")
    return resolved
