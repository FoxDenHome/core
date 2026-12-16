"""Pure URL/string helpers (no I/O — these are the parts worth unit-testing)."""

from __future__ import annotations

import re
from dataclasses import dataclass
from pathlib import Path
from typing import Final
from urllib.parse import unquote, urljoin, urlparse

#: Hosts NVIDIA actually serves firmware blobs from.
FIRMWARE_HOSTS: Final[frozenset[str]] = frozenset(
    {
        "mellanox.com",
        "www.mellanox.com",
        "content.mellanox.com",
        "network.nvidia.com",
        "www.nvidia.com",
        "downloads.nvidia.com",
    }
)
FIRMWARE_SUFFIXES: Final[tuple[str, ...]] = (
    ".bin.zip",
    ".bin.tgz",
    ".bin",
    ".mfa",
    ".mfa2",
    ".pldm",
    ".pldm.zip",
    ".tgz",
    ".tar.gz",
    ".zip",
)

_URL_RE: Final = re.compile(r"""(?:https?:)?//[^\s"'<>()\\\]}]+""", re.IGNORECASE)
_VERSION_RE: Final = re.compile(r"rel-(\d+)_(\d+)_(\d+)", re.IGNORECASE)
_PSID_RE: Final = re.compile(r"\b(MT_\d{10,})\b")


def normalise_card_name(name: str) -> str:
    """Fold a human card name onto its URL slug.

    >>> normalise_card_name("ConnectX®-6 Dx")
    'connectx6dx'
    """
    return re.sub(r"[^a-z0-9]+", "", name.lower())


def extract_urls(blob: str, *, base: str | None = None) -> set[str]:
    """Pull every URL-shaped substring out of arbitrary text (HTML, JSON, JS)."""
    found: set[str] = set()
    for match in _URL_RE.finditer(blob):
        raw = match.group(0).rstrip(".,;:")
        if raw.startswith("//"):
            raw = f"https:{raw}"
        found.add(unquote(raw) if "%" in raw else raw)
    if base:
        found |= {urljoin(base, m) for m in re.findall(r'href="(/[^"\s]+)"', blob)}
    return found


def looks_like_firmware(url: str) -> bool:
    """True for URLs that plausibly point at a firmware image rather than a doc."""
    # helper.php sometimes returns URLs with a trailing newline; urlparse
    # silently strips \r\n\t, so a dirty URL would otherwise sail through here
    # and only blow up at request time.
    if url != url.strip() or any(c.isspace() for c in url):
        return False
    try:
        parsed = urlparse(url)
    except ValueError:
        return False
    if parsed.scheme not in {"http", "https"} or parsed.hostname is None:
        return False
    if parsed.hostname.lower() not in FIRMWARE_HOSTS:
        return False
    path = parsed.path.lower()
    if not path.endswith(FIRMWARE_SUFFIXES):
        return False
    name = path.rsplit("/", 1)[-1]
    # Filter out release notes / user manuals that also ship as .zip.
    return "/downloads/firmware" in path or name.startswith(("fw-", "fw_")) or "rel-" in name


def prefer_https(url: str) -> str:
    """Canonicalise scheme so the same file found as http:// and https:// merges to one record."""
    return f"https://{url[7:]}" if url.startswith("http://") else url


def parse_version(url: str) -> str | None:
    """Extract the dotted firmware version from a canonical NVIDIA filename.

    >>> parse_version("https://x/fw-4125-rel-22_36_1010-MCX623106AN.bin.zip")
    '22.36.1010'
    """
    if match := _VERSION_RE.search(url):
        return ".".join(match.groups())
    return None


def parse_psid(text: str) -> str | None:
    match = _PSID_RE.search(text)
    return match.group(1) if match else None


_HEX_DIGITS: Final = frozenset("0123456789abcdef")


def clean_hex_digest(value: str | None, nibbles: int) -> str | None:
    """Lower-case and validate a hex digest of exactly ``nibbles`` characters.

    Upstream metadata occasionally carries ``"N/A"``, an empty string or stray
    whitespace where a checksum should be; those all come back as ``None``.

    >>> clean_hex_digest("  7A64D06E2D220E3A5AA5E63C486E2136 ", 32)
    '7a64d06e2d220e3a5aa5e63c486e2136'
    >>> clean_hex_digest("N/A", 32) is None
    True
    """
    if not value:
        return None
    cleaned = value.strip().lower()
    if len(cleaned) == nibbles and set(cleaned) <= _HEX_DIGITS:
        return cleaned
    return None


@dataclass(frozen=True, slots=True)
class FileHashes:
    """An ``md5`` / ``sha256`` pair as published by a source; either may be absent."""

    md5: str | None = None
    sha256: str | None = None

    def __bool__(self) -> bool:
        return self.md5 is not None or self.sha256 is not None

    @classmethod
    def parse(cls, *, md5: str | None = None, sha256: str | None = None) -> FileHashes:
        """Build from raw metadata strings, discarding anything not a real digest."""
        return cls(md5=clean_hex_digest(md5, 32), sha256=clean_hex_digest(sha256, 64))

    def or_(self, fallback: FileHashes) -> FileHashes:
        """This pair, falling back to ``fallback`` for whichever digest is missing."""
        return FileHashes(md5=self.md5 or fallback.md5, sha256=self.sha256 or fallback.sha256)


def local_path_for(root: Path, url: str) -> Path:
    """Map a remote URL onto a stable, collision-free path under ``root``."""
    parsed = urlparse(url)
    parts = [p for p in parsed.path.split("/") if p and p not in {".", ".."}]
    return root.joinpath("files", parsed.hostname or "unknown", *parts)
