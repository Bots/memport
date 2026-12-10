"""portmem: portable memory for LLMs.

Three storage tiers, one philosophy: everything lives in plain local
files (SQLite databases, markdown), so the memory survives switching
agents, models, or providers. Nothing here depends on any vendor's
API to be *read* -- only the optional upgrade paths (API embeddings,
LLM-backed routing) do, and both are opt-in.

Tiers:
  structured.py  -- exact facts (SQLite table, key/value + entity rows)
  vector.py      -- fuzzy semantic recall (SQLite + local embeddings)
  wiki.py        -- curated, cross-linked, human-readable synthesis
                    (markdown files, Karpathy LLM-wiki convention)
  router.py      -- decides where a new memory goes, and where a
                    query should look, across all three tiers
"""

from portmem.memory import PortableMemory

__all__ = ["PortableMemory"]
__version__ = "0.1.0"
