#!/usr/bin/env python3
"""Fetch the Windows ADI libraries anisette-on-wine loads.

Apple's licence doesn't let us redistribute them, so they never enter the
Nix store. This pulls iCloud for Windows from the Microsoft Store's update
service (FE3) on the host, checks it against a pinned hash and extracts only
the DLLs CoreFoundation, AOSKit and CoreADI64 need. The helper calls AOSKit
at fixed offsets, so the version is pinned exactly.
"""

import argparse
import hashlib
import os
import shutil
import ssl
import sys
import tempfile
import urllib.request
import zipfile
from pathlib import Path
from xml.dom import minidom

# AppleInc.iCloud_15.10.39.0_x64__nzyj5cx40ttqa (Store product 9PKTQ5699M62)
UPDATE_ID = "0ef3dc07-1ed5-4a0a-b1a0-2b30004f84e6"
REVISION = "1"
FILE_DIGEST = "82b96add-40e1-4acf-abb3-cc66c4f4f61e"
PACKAGE_SIZE = 352738089
PACKAGE_SHA256 = "bdca7b5b8b2819d758cd7ba4ea25bd87b7cca1ae7dc25627e6cd02248d8d38ca"
MARKER = ".icloud-15.10.39"

# CoreFoundation, AOSKit and CoreADI64 plus everything they import from the
# iCloud directory (the rest of their imports are Windows DLLs Wine provides)
FILES = (
    "AOSKit.dll",
    "ASL.dll",
    "CFNetwork.dll",
    "CoreADI64.dll",
    "CoreFoundation.dll",
    "icudt62.dll",
    "libdispatch.dll",
    "libicuin.dll",
    "libicuuc.dll",
    "libxml2.dll",
    "objc.dll",
    "pthreadVC2.dll",
    "SQLite3.dll",
    "zlib1.dll",
)
DIRECTORIES = ("CFNetwork.resources", "CoreFoundation.resources")

FE3_URL = "https://fe3.delivery.mp.microsoft.com/ClientWebService/client.asmx/secured"
# GetExtendedUpdateInfo2 for one update, as the Store client sends it
FE3_REQUEST = """<s:Envelope xmlns:a="http://www.w3.org/2005/08/addressing" xmlns:s="http://www.w3.org/2003/05/soap-envelope">
<s:Header>
<a:Action s:mustUnderstand="1">http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService/GetExtendedUpdateInfo2</a:Action>
<a:MessageID>urn:uuid:2cc99c2e-3b3e-4fb1-9e31-0cd30e6f43a0</a:MessageID>
<a:To s:mustUnderstand="1">https://fe3.delivery.mp.microsoft.com/ClientWebService/client.asmx/secured</a:To>
<o:Security s:mustUnderstand="1" xmlns:o="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd">
<Timestamp xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">
<Created>2017-08-01T00:29:01.868Z</Created>
<Expires>2017-08-01T00:34:01.868Z</Expires>
</Timestamp>
<wuws:WindowsUpdateTicketsToken wsu:id="ClientMSA" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd" xmlns:wuws="http://schemas.microsoft.com/msus/2014/10/WindowsUpdateAuthorization">
<TicketType Name="MSA" Version="1.0" Policy="MBI_SSL"><User /></TicketType>
</wuws:WindowsUpdateTicketsToken>
</o:Security>
</s:Header>
<s:Body>
<GetExtendedUpdateInfo2 xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
<updateIDs><UpdateIdentity><UpdateID>{update_id}</UpdateID><RevisionNumber>{revision}</RevisionNumber></UpdateIdentity></updateIDs>
<infoTypes><XmlUpdateFragmentType>FileUrl</XmlUpdateFragmentType></infoTypes>
<deviceAttributes>FlightRing=Retail;DeviceFamily=Windows.Desktop;OSArchitecture=AMD64;OSVersion=10.0.19045.0;App=WU;AppVer=10.0.19045.0</deviceAttributes>
</GetExtendedUpdateInfo2>
</s:Body>
</s:Envelope>"""


def package_url(ca_file: str) -> str:
    # fe3.delivery.mp.microsoft.com chains to Microsoft Root Certificate
    # Authority 2011, which isn't in the usual Linux CA bundles
    context = ssl.create_default_context(cafile=ca_file)
    body = FE3_REQUEST.format(update_id=UPDATE_ID, revision=REVISION).encode()
    request = urllib.request.Request(
        FE3_URL,
        body,
        {"Content-Type": "application/soap+xml; charset=utf-8"},
    )
    with urllib.request.urlopen(request, timeout=60, context=context) as response:
        document = minidom.parseString(response.read())
    for node in document.getElementsByTagName("Url"):
        url = node.firstChild.data if node.firstChild else ""
        if FILE_DIGEST in url:
            return url
    raise RuntimeError("FE3 returned no download URL for the iCloud package")


def download(url: str, destination: Path) -> None:
    digest = hashlib.sha256()
    size = 0
    with (
        urllib.request.urlopen(url, timeout=60) as response,
        destination.open("wb") as out,
    ):
        while chunk := response.read(1 << 20):
            digest.update(chunk)
            size += len(chunk)
            out.write(chunk)
    # The download itself is plain HTTP, so the pinned hash is what we trust
    if size != PACKAGE_SIZE or digest.hexdigest() != PACKAGE_SHA256:
        raise RuntimeError(
            f"iCloud package doesn't match the pinned hash ({size} bytes, sha256 {digest.hexdigest()})"
        )


def wanted(name: str) -> bool:
    parts = name.split("/")
    if len(parts) < 2 or parts[0] != "iCloud" or ".." in parts:
        return False
    if len(parts) == 2:
        return parts[1] in FILES
    return parts[1] in DIRECTORIES


def extract(package: Path, destination: Path) -> None:
    with zipfile.ZipFile(package) as archive:
        members = [
            info
            for info in archive.infolist()
            if not info.is_dir() and wanted(info.filename)
        ]
        found = {info.filename.split("/")[1] for info in members}
        missing = (set(FILES) | set(DIRECTORIES)) - found
        if missing:
            raise RuntimeError(f"iCloud package lacks {', '.join(sorted(missing))}")
        for info in members:
            target = destination.joinpath(*info.filename.split("/")[1:])
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.open(info) as source, target.open("wb") as out:
                shutil.copyfileobj(source, out)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "destination", type=Path, help="directory to put the iCloud libraries in"
    )
    args = parser.parse_args()

    destination: Path = args.destination
    if (destination / MARKER).is_file():
        return 0

    ca_file = os.environ.get("FE3_CA_FILE")
    if not ca_file:
        print(
            "FE3_CA_FILE must point at Microsoft Root Certificate Authority 2011",
            file=sys.stderr,
        )
        return 1

    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=destination.parent, prefix=".icloud-") as work:
        work_dir = Path(work)
        package = work_dir / "icloud.appx"
        print(
            "Fetching iCloud for Windows 15.10.39 from the Microsoft Store",
            file=sys.stderr,
        )
        download(package_url(ca_file), package)
        staging = work_dir / "iCloud"
        extract(package, staging)
        (staging / MARKER).touch()
        if destination.exists():
            shutil.rmtree(destination)
        staging.rename(destination)
    print(f"iCloud libraries ready in {destination}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
