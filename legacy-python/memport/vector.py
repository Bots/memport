"""Tier 2: fuzzy semantic recall.

A local embedding model (no API key, no network call after the
one-time model download) plus a plain SQLite table storing each
chunk's text and its embedding as a float32 BLOB. Similarity search
is brute-force cosine over everything in memory -- perfectly fine up
to tens of thousands of chunks, which covers "one person's memory"
with a lot of headroom. If this ever needs to scale past that, the
fix is a real vector index (sqlite-vec, qdrant, etc.) behind the same
EmbeddingBackend/VectorStore interface, not a rewrite.

Portability: one .db file. The embedding model itself is also fully
local (ONNX via fastembed) so a fresh machine just re-downloads the
~50-100MB model once; nothing about the *memory* depends on a vendor.
"""

from __future__ import annotations

import sqlite3
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Protocol

import numpy as np

DEFAULT_LOCAL_MODEL = "BAAI/bge-small-en-v1.5"  # 384-dim, CPU-friendly, no API key


class EmbeddingBackend(Protocol):
    """Anything that turns text into fixed-size vectors. Swap in an API
    backend (OpenAI, Voyage, Gemini) later by implementing this same
    interface -- the vector store doesn't care which one it's given."""

    dim: int

    def embed(self, texts: list[str]) -> np.ndarray: ...


class LocalEmbedder:
    """fastembed-backed, fully offline after the first model fetch."""

    def __init__(self, model_name: str = DEFAULT_LOCAL_MODEL):
        from fastembed import TextEmbedding

        self._model = TextEmbedding(model_name=model_name)
        self.model_name = model_name
        # fastembed models vary in output dim; probe once rather than hardcode.
        probe = next(self._model.embed(["dimension probe"]))
        self.dim = len(probe)

    def embed(self, texts: list[str]) -> np.ndarray:
        if not texts:
            return np.zeros((0, self.dim), dtype=np.float32)
        vecs = list(self._model.embed(texts))
        return np.asarray(vecs, dtype=np.float32)


@dataclass
class Hit:
    id: int
    text: str
    source: str
    tags: str
    score: float
    created: float


SCHEMA = """
CREATE TABLE IF NOT EXISTS chunks (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    text    TEXT NOT NULL,
    source  TEXT NOT NULL,
    tags    TEXT NOT NULL DEFAULT '',
    created REAL NOT NULL,
    model   TEXT NOT NULL,
    dim     INTEGER NOT NULL,
    vector  BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunks_source ON chunks(source);
"""


class VectorStore:
    """Chunk-level semantic memory: add(text) embeds + stores it,
    search(query) returns the nearest chunks by cosine similarity."""

    def __init__(self, db_path: str | Path, embedder: EmbeddingBackend | None = None):
        self.db_path = Path(db_path)
        self.db_path.parent.mkdir(parents=True, exist_ok=True)
        self._conn = sqlite3.connect(self.db_path)
        self._conn.executescript(SCHEMA)
        self._conn.commit()
        self.embedder = embedder or LocalEmbedder()

    def add(self, text: str, source: str = "unknown", tags: str = "") -> int:
        vec = self.embedder.embed([text])[0]
        cur = self._conn.execute(
            "INSERT INTO chunks (text, source, tags, created, model, dim, vector) "
            "VALUES (?, ?, ?, ?, ?, ?, ?)",
            (
                text,
                source,
                tags,
                time.time(),
                getattr(self.embedder, "model_name", "unknown"),
                self.embedder.dim,
                vec.astype(np.float32).tobytes(),
            ),
        )
        self._conn.commit()
        return cur.lastrowid

    def add_many(self, texts: list[str], source: str = "unknown", tags: str = "") -> list[int]:
        if not texts:
            return []
        vecs = self.embedder.embed(texts)
        now = time.time()
        model_name = getattr(self.embedder, "model_name", "unknown")
        ids = []
        for text, vec in zip(texts, vecs):
            cur = self._conn.execute(
                "INSERT INTO chunks (text, source, tags, created, model, dim, vector) "
                "VALUES (?, ?, ?, ?, ?, ?, ?)",
                (text, source, tags, now, model_name, self.embedder.dim, vec.astype(np.float32).tobytes()),
            )
            ids.append(cur.lastrowid)
        self._conn.commit()
        return ids

    def search(self, query: str, top_k: int = 5, source: str | None = None) -> list[Hit]:
        rows_sql = "SELECT id, text, source, tags, created, vector FROM chunks"
        params: tuple = ()
        if source:
            rows_sql += " WHERE source = ?"
            params = (source,)
        rows = self._conn.execute(rows_sql, params).fetchall()
        if not rows:
            return []

        qvec = self.embedder.embed([query])[0].astype(np.float32)
        qnorm = np.linalg.norm(qvec) or 1.0

        mat = np.stack([np.frombuffer(r[5], dtype=np.float32) for r in rows])
        norms = np.linalg.norm(mat, axis=1)
        norms[norms == 0] = 1.0
        sims = (mat @ qvec) / (norms * qnorm)

        order = np.argsort(-sims)[:top_k]
        return [
            Hit(
                id=rows[i][0],
                text=rows[i][1],
                source=rows[i][2],
                tags=rows[i][3],
                score=float(sims[i]),
                created=rows[i][4],
            )
            for i in order
        ]

    def delete_source(self, source: str) -> int:
        cur = self._conn.execute("DELETE FROM chunks WHERE source = ?", (source,))
        self._conn.commit()
        return cur.rowcount

    def count(self) -> int:
        return self._conn.execute("SELECT COUNT(*) FROM chunks").fetchone()[0]

    def sources(self) -> list[str]:
        rows = self._conn.execute("SELECT DISTINCT source FROM chunks ORDER BY source").fetchall()
        return [r[0] for r in rows]

    def close(self) -> None:
        self._conn.close()
