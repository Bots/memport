"""Tier 1: structured facts.

A plain SQLite table of key/value facts, optionally grouped under an
entity (a person, a project, "self"). This is the tier for things
you'd want to look up by exact key, not search semantically: a
preference, a setting, someone's birthday, a project's repo URL.

Portability: one .db file. Copy it, git-track it (it's just a file;
binary diffs aren't pretty but history still works), done.
"""

from __future__ import annotations

import sqlite3
import time
from dataclasses import dataclass
from pathlib import Path


@dataclass
class Fact:
    entity: str
    key: str
    value: str
    updated: float
    source: str | None = None

    def age_seconds(self) -> float:
        return time.time() - self.updated


SCHEMA = """
CREATE TABLE IF NOT EXISTS facts (
    entity  TEXT NOT NULL,
    key     TEXT NOT NULL,
    value   TEXT NOT NULL,
    source  TEXT,
    updated REAL NOT NULL,
    PRIMARY KEY (entity, key)
);
CREATE INDEX IF NOT EXISTS idx_facts_entity ON facts(entity);
"""


class StructuredStore:
    """Exact-lookup facts, keyed by (entity, key)."""

    def __init__(self, db_path: str | Path):
        self.db_path = Path(db_path)
        self.db_path.parent.mkdir(parents=True, exist_ok=True)
        self._conn = sqlite3.connect(self.db_path)
        self._conn.executescript(SCHEMA)
        self._conn.commit()

    def set(self, entity: str, key: str, value: str, source: str | None = None) -> None:
        self._conn.execute(
            "INSERT INTO facts (entity, key, value, source, updated) VALUES (?, ?, ?, ?, ?) "
            "ON CONFLICT(entity, key) DO UPDATE SET value=excluded.value, "
            "source=excluded.source, updated=excluded.updated",
            (entity, key, value, source, time.time()),
        )
        self._conn.commit()

    def get(self, entity: str, key: str) -> Fact | None:
        row = self._conn.execute(
            "SELECT entity, key, value, updated, source FROM facts WHERE entity=? AND key=?",
            (entity, key),
        ).fetchone()
        return Fact(*row) if row else None

    def entity_facts(self, entity: str) -> list[Fact]:
        rows = self._conn.execute(
            "SELECT entity, key, value, updated, source FROM facts WHERE entity=? ORDER BY key",
            (entity,),
        ).fetchall()
        return [Fact(*r) for r in rows]

    def search_keys(self, term: str) -> list[Fact]:
        """Substring match over entity/key/value -- not semantic, just exact-ish lookup
        for when the caller doesn't know the precise key."""
        rows = self._conn.execute(
            "SELECT entity, key, value, updated, source FROM facts "
            "WHERE entity LIKE ? OR key LIKE ? OR value LIKE ? ORDER BY updated DESC",
            (f"%{term}%", f"%{term}%", f"%{term}%"),
        ).fetchall()
        return [Fact(*r) for r in rows]

    def delete(self, entity: str, key: str) -> bool:
        cur = self._conn.execute("DELETE FROM facts WHERE entity=? AND key=?", (entity, key))
        self._conn.commit()
        return cur.rowcount > 0

    def all_entities(self) -> list[str]:
        rows = self._conn.execute("SELECT DISTINCT entity FROM facts ORDER BY entity").fetchall()
        return [r[0] for r in rows]

    def count(self) -> int:
        return self._conn.execute("SELECT COUNT(*) FROM facts").fetchone()[0]

    def close(self) -> None:
        self._conn.close()
