"""Values shared across the discovery, mirroring, and CLI modules."""

from __future__ import annotations

import logging
from typing import Final

log = logging.getLogger("nvfw")

INDEX_URL: Final = "https://network.nvidia.com/support/firmware/firmware-downloads/"
USER_AGENT: Final = "nvfw-mirror/1.0 (+firmware archival; contact your admin)"
