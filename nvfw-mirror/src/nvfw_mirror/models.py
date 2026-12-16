"""The persisted per-card firmware index."""

from __future__ import annotations

import json
from collections.abc import Mapping
from dataclasses import asdict, dataclass, field
from datetime import UTC, datetime
from pathlib import Path
from typing import Any, Self

from nvfw_mirror.urls import FileHashes, local_path_for, parse_version


def _now() -> str:
    return datetime.now(UTC).isoformat(timespec="seconds")


@dataclass(slots=True)
class Record:
    """One mirrored firmware file, as persisted in the per-card index."""

    url: str
    path: str
    version: str | None = None
    #: Digests of the bytes actually mirrored (filled in on download).
    sha256: str | None = None
    md5: str | None = None
    size: int | None = None
    etag: str | None = None
    last_modified: str | None = None
    #: Digests upstream publishes for this file, if any; downloads are checked
    #: against these and a mismatch is refused.
    expected_sha256: str | None = None
    expected_md5: str | None = None
    first_seen: str = field(default_factory=_now)
    last_seen: str = field(default_factory=_now)
    still_listed: bool = True

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> Self:
        known = set(cls.__slots__)  # type: ignore[attr-defined]
        return cls(**{k: v for k, v in data.items() if k in known})


@dataclass(slots=True)
class CardIndex:
    slug: str
    page_url: str
    updated: str = field(default_factory=_now)
    records: dict[str, Record] = field(default_factory=dict)

    @classmethod
    def load(cls, path: Path, slug: str, page_url: str) -> Self:
        if not path.exists():
            return cls(slug=slug, page_url=page_url)
        data = json.loads(path.read_text())
        return cls(
            slug=data.get("slug", slug),
            page_url=data.get("page_url", page_url),
            updated=data.get("updated", _now()),
            records={url: Record.from_dict(rec) for url, rec in data.get("records", {}).items()},
        )

    def save(self, path: Path) -> None:
        self.updated = _now()
        payload = {
            "slug": self.slug,
            "page_url": self.page_url,
            "updated": self.updated,
            "records": {url: asdict(rec) for url, rec in sorted(self.records.items())},
        }
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_suffix(".json.tmp")
        tmp.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n")
        tmp.replace(path)

    def merge(self, discovered: Mapping[str, FileHashes], root: Path) -> list[Record]:
        """Fold freshly discovered URLs (with any upstream hashes) into the index.

        Strictly additive: records for URLs no longer discovered are kept and
        just marked ``still_listed = False``. Upstream checksums are recorded
        when present and left untouched when a later crawl no longer reports
        them, so a hash once seen is not lost.
        """
        for url, record in self.records.items():
            record.still_listed = url in discovered
            if record.still_listed:
                record.last_seen = _now()
            _adopt_hashes(record, discovered.get(url))
        for url in sorted(discovered.keys() - self.records.keys()):
            record = Record(
                url=url,
                path=str(local_path_for(root, url).relative_to(root)),
                version=parse_version(url),
            )
            _adopt_hashes(record, discovered[url])
            self.records[url] = record
        return list(self.records.values())


def _adopt_hashes(record: Record, hashes: FileHashes | None) -> None:
    """Copy any upstream-published digests onto ``record``, keeping prior ones."""
    if hashes is None:
        return
    if hashes.sha256:
        record.expected_sha256 = hashes.sha256
    if hashes.md5:
        record.expected_md5 = hashes.md5
