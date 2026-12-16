"""Tests for the pure URL/string helpers."""

from __future__ import annotations

from pathlib import Path

from nvfw_mirror.urls import (
    extract_urls,
    local_path_for,
    looks_like_firmware,
    normalise_card_name,
    parse_psid,
    parse_version,
    prefer_https,
)


class TestNormaliseCardName:
    def test_strips_punctuation_and_lowercases(self) -> None:
        assert normalise_card_name("ConnectX®-6 Dx") == "connectx6dx"

    def test_strips_dashes_from_already_dashed_slugs(self) -> None:
        # This is exactly why resolve_cards() has to normalise both sides of
        # the comparison: a slug like "is3-is" doesn't survive round-tripping
        # through this function unchanged.
        assert normalise_card_name("is3-is") == "is3is"


class TestExtractUrls:
    def test_finds_bare_url_and_strips_trailing_punctuation(self) -> None:
        blob = "Download it from https://example.com/fw.zip. Thanks."
        assert "https://example.com/fw.zip" in extract_urls(blob)

    def test_upgrades_protocol_relative_url_to_https(self) -> None:
        blob = 'src="//cdn.example.com/x.bin"'
        assert "https://cdn.example.com/x.bin" in extract_urls(blob)

    def test_unquotes_percent_encoded_url(self) -> None:
        blob = "https://example.com/fw%2Dtest.zip"
        assert "https://example.com/fw-test.zip" in extract_urls(blob)

    def test_resolves_relative_href_against_base(self) -> None:
        blob = '<a href="/downloads/firmware/fw-x.bin.zip">download</a>'
        urls = extract_urls(blob, base="https://example.com/support/firmware/foo")
        assert "https://example.com/downloads/firmware/fw-x.bin.zip" in urls

    def test_relative_href_ignored_without_base(self) -> None:
        blob = '<a href="/downloads/firmware/fw-x.bin.zip">download</a>'
        assert extract_urls(blob) == set()

    def test_href_spanning_a_newline_is_not_captured(self) -> None:
        blob = '<a href="/downloads/firmware/fw-x\n-y.bin.zip">download</a>'
        assert extract_urls(blob, base="https://example.com/s/") == set()


class TestLooksLikeFirmware:
    def test_true_for_canonical_download_path(self) -> None:
        url = "https://www.mellanox.com/downloads/firmware/fw-ConnectX6Dx-rel-22_50_1002.bin.zip"
        assert looks_like_firmware(url)

    def test_true_for_fw_prefixed_name_outside_downloads_path(self) -> None:
        url = "https://content.mellanox.com/other/fw-something.tgz"
        assert looks_like_firmware(url)

    def test_true_for_rel_marker_in_name(self) -> None:
        url = "https://content.mellanox.com/other/somefile-rel-1_2_3.zip"
        assert looks_like_firmware(url)

    def test_false_for_disallowed_host(self) -> None:
        url = "https://example.com/downloads/firmware/fw-x.bin.zip"
        assert not looks_like_firmware(url)

    def test_false_for_non_firmware_suffix(self) -> None:
        # Release notes / manuals ship from the same directory as .pdf.
        url = "https://www.mellanox.com/downloads/firmware/release-notes.pdf"
        assert not looks_like_firmware(url)

    def test_false_for_unrelated_zip_without_firmware_markers(self) -> None:
        url = "https://www.mellanox.com/software/mytool.zip"
        assert not looks_like_firmware(url)

    def test_false_for_unparseable_url(self) -> None:
        assert not looks_like_firmware("http://[::1")

    def test_false_for_url_with_embedded_whitespace(self) -> None:
        # helper.php sometimes appends a newline; urlparse silently strips it,
        # so this has to be rejected before parsing or it 500s at request time.
        url = "https://www.mellanox.com/downloads/firmware/fw-ConnectX5-rel-16_23_1020-X.bin.zip\n"
        assert not looks_like_firmware(url)


class TestPreferHttps:
    def test_upgrades_http_to_https(self) -> None:
        assert prefer_https("http://example.com/fw.zip") == "https://example.com/fw.zip"

    def test_leaves_https_unchanged(self) -> None:
        url = "https://example.com/fw.zip"
        assert prefer_https(url) == url


class TestParseVersion:
    def test_extracts_dotted_version(self) -> None:
        url = "https://x/fw-4125-rel-22_36_1010-MCX623106AN.bin.zip"
        assert parse_version(url) == "22.36.1010"

    def test_none_when_absent(self) -> None:
        assert parse_version("https://x/fw-no-version-here.zip") is None


class TestParsePsid:
    def test_extracts_psid(self) -> None:
        assert parse_psid("board PSID: MT_0000000430 done") == "MT_0000000430"

    def test_none_when_absent(self) -> None:
        assert parse_psid("no psid in this text") is None


class TestLocalPathFor:
    def test_maps_host_and_path_under_root(self) -> None:
        root = Path("/srv/mirror")
        url = "https://www.mellanox.com/downloads/firmware/fw-x.bin.zip"
        expected = root / "files" / "www.mellanox.com" / "downloads" / "firmware" / "fw-x.bin.zip"
        assert local_path_for(root, url) == expected

    def test_drops_dot_and_dotdot_segments(self) -> None:
        root = Path("/srv/mirror")
        url = "https://www.mellanox.com/a/../b/./fw-x.zip"
        result = local_path_for(root, url)
        assert ".." not in result.parts
        assert "." not in result.parts
