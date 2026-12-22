"""What was decided about each file, so that no file is looked at twice."""

import sqlite3
import threading
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class Entry:
    path: str
    size: int
    mtime_ns: int
    # "done", "skipped" or "failed"
    result: str
    detail: str
    saved: int


class State:
    def __init__(self, path: Path) -> None:
        path.parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        self._db = sqlite3.connect(path, check_same_thread=False)
        self._db.execute(
            "CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, size INTEGER NOT NULL,"
            " mtime_ns INTEGER NOT NULL, result TEXT NOT NULL, detail TEXT NOT NULL,"
            " saved INTEGER NOT NULL)"
        )

    def known(self, path: Path, size: int, mtime_ns: int) -> Entry | None:
        """What we know about the file, unless it changed since."""
        with self._lock:
            row = self._db.execute(
                "SELECT * FROM files WHERE path = ? AND size = ? AND mtime_ns = ?",
                (str(path), size, mtime_ns),
            ).fetchone()
        return Entry(*row) if row else None

    def record(self, entry: Entry) -> None:
        with self._lock, self._db:
            self._db.execute(
                "INSERT OR REPLACE INTO files VALUES (?, ?, ?, ?, ?, ?)",
                (
                    *(entry.path, entry.size, entry.mtime_ns),
                    *(entry.result, entry.detail, entry.saved),
                ),
            )

    def entries(self) -> Iterator[Entry]:
        with self._lock:
            rows = self._db.execute("SELECT * FROM files ORDER BY path").fetchall()
        for row in rows:
            yield Entry(*row)
