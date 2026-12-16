"""Tests for the persisted per-card firmware index."""

from __future__ import annotations

import json
from pathlib import Path

from nvfw_mirror.models import CardIndex, Record
from nvfw_mirror.urls import FileHashes


class TestRecordFromDict:
    def test_keeps_only_known_fields(self) -> None:
        record = Record.from_dict({"url": "https://x/f.zip", "path": "f.zip", "bogus": "ignored"})
        assert record.url == "https://x/f.zip"
        assert record.path == "f.zip"
        assert not hasattr(record, "bogus")

    def test_defaults(self) -> None:
        record = Record.from_dict({"url": "https://x/f.zip", "path": "f.zip"})
        assert record.version is None
        assert record.sha256 is None
        assert record.still_listed is True
        assert record.first_seen and record.last_seen


class TestCardIndexLoad:
    def test_missing_file_returns_empty_index(self, tmp_path: Path) -> None:
        index = CardIndex.load(tmp_path / "missing.json", "connectx6dx", "https://x/connectx6dx")
        assert index.slug == "connectx6dx"
        assert index.page_url == "https://x/connectx6dx"
        assert index.records == {}


class TestCardIndexSaveLoad:
    def test_round_trips(self, tmp_path: Path) -> None:
        path = tmp_path / "index.json"
        index = CardIndex(slug="switchib", page_url="https://x/switchib")
        index.records["https://x/fw.zip"] = Record(url="https://x/fw.zip", path="files/fw.zip")

        index.save(path)
        reloaded = CardIndex.load(path, "switchib", "https://x/switchib")

        assert reloaded.slug == "switchib"
        assert set(reloaded.records) == {"https://x/fw.zip"}
        assert reloaded.records["https://x/fw.zip"].path == "files/fw.zip"

    def test_writes_atomically_leaving_no_tmp_file(self, tmp_path: Path) -> None:
        path = tmp_path / "index.json"
        CardIndex(slug="s", page_url="https://x/s").save(path)
        assert path.exists()
        assert not path.with_suffix(".json.tmp").exists()

    def test_output_is_sorted_and_pretty_printed(self, tmp_path: Path) -> None:
        path = tmp_path / "index.json"
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/b.zip"] = Record(url="https://x/b.zip", path="b.zip")
        index.records["https://x/a.zip"] = Record(url="https://x/a.zip", path="a.zip")
        index.save(path)

        payload = json.loads(path.read_text())
        assert list(payload["records"]) == ["https://x/a.zip", "https://x/b.zip"]


class TestCardIndexMerge:
    def test_adds_new_records_with_derived_path_and_version(self, tmp_path: Path) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        url = "https://www.mellanox.com/downloads/firmware/fw-x-rel-22_50_1002.bin.zip"

        records = index.merge({url: FileHashes()}, tmp_path)

        assert len(records) == 1
        assert records[0].url == url
        assert records[0].version == "22.50.1002"
        name = url.rsplit("/", 1)[-1]
        expected = tmp_path / "files" / "www.mellanox.com" / "downloads" / "firmware" / name
        assert records[0].path == str(expected.relative_to(tmp_path))

    def test_is_strictly_additive_never_dropping_old_records(self, tmp_path: Path) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/old.zip"] = Record(url="https://x/old.zip", path="old.zip")

        records = index.merge({"https://x/new.zip": FileHashes()}, tmp_path)

        urls = {r.url for r in records}
        assert urls == {"https://x/old.zip", "https://x/new.zip"}

    def test_marks_records_no_longer_listed_without_removing_them(self, tmp_path: Path) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/old.zip"] = Record(url="https://x/old.zip", path="old.zip")

        index.merge({}, tmp_path)

        assert "https://x/old.zip" in index.records
        assert index.records["https://x/old.zip"].still_listed is False

    def test_relists_a_record_that_reappears(self, tmp_path: Path) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/f.zip"] = Record(
            url="https://x/f.zip", path="f.zip", still_listed=False
        )

        index.merge({"https://x/f.zip": FileHashes()}, tmp_path)

        assert index.records["https://x/f.zip"].still_listed is True

    def test_records_upstream_checksums_on_new_and_existing_records(self, tmp_path: Path) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/old.zip"] = Record(url="https://x/old.zip", path="old.zip")

        index.merge(
            {
                "https://x/old.zip": FileHashes(md5="a" * 32, sha256="b" * 64),
                "https://x/new.zip": FileHashes(sha256="c" * 64),
            },
            tmp_path,
        )

        assert index.records["https://x/old.zip"].expected_md5 == "a" * 32
        assert index.records["https://x/old.zip"].expected_sha256 == "b" * 64
        assert index.records["https://x/new.zip"].expected_sha256 == "c" * 64
        assert index.records["https://x/new.zip"].expected_md5 is None

    def test_keeps_a_previously_seen_checksum_when_upstream_stops_reporting_it(
        self, tmp_path: Path
    ) -> None:
        index = CardIndex(slug="s", page_url="https://x/s")
        index.records["https://x/f.zip"] = Record(
            url="https://x/f.zip", path="f.zip", expected_sha256="d" * 64
        )

        index.merge({"https://x/f.zip": FileHashes()}, tmp_path)

        assert index.records["https://x/f.zip"].expected_sha256 == "d" * 64
