# portmem

**Portable memory for LLMs.** Switch models, switch agents, switch
providers next week, and you don't start over.

Every AI product you use is trying to own your memory. ChatGPT
remembers things about you inside ChatGPT. Claude remembers things
inside Claude. Switch tools and you re-explain everything, every
time, forever. `portmem` is the opposite bet: your memory lives in
plain local files, not inside any one vendor's product, so any agent
you point at the same directory picks up exactly where the last one
left off.

## What it actually is

Three storage tiers, one router deciding where things go:

| Tier | What it's for | How it's stored |
|---|---|---|
| **Structured** | Exact facts: preferences, settings, a person's email, a project's repo URL | SQLite table, key/value by entity |
| **Vector** | Fuzzy semantic recall: "what did I say about X" | SQLite + local embeddings (fastembed, no API key), brute-force cosine search |
| **Wiki** | Curated, cross-linked synthesis: pages worth reading, not just retrieving | Markdown files, [Karpathy's LLM-wiki convention](https://gist.github.com/karpathy/442a6bf555914893e9891c11519de94f) (`SCHEMA.md`, `index.md`, `log.md`) |

A heuristic router decides, per write, where something belongs:
"my favorite editor is neovim" becomes a structured fact (and still
gets embedded, as a safety net). A 500-word note about a project gets
embedded and flagged for a wiki page. Everything always lands in the
vector tier at minimum, so nothing is ever silently dropped just
because the heuristic missed a pattern.

Everything is local-first. The embedding model (`BAAI/bge-small-en-v1.5`
via `fastembed`, ONNX, CPU) downloads once and then runs fully offline
-- no API key required for the core loop. An API-based embedder can be
swapped in later behind the same interface if you want higher-quality
embeddings; it's optional, never required.

## Why this matters

Point today's agent at `~/.portmem`. Next month when a better model
ships, point *that* agent at the same directory. It reads three files
(schema, index, recent log) and the recent facts/vectors tables, and
it's caught up. The memory was never inside the tool. It was always
just files you own, in formats (SQLite, markdown) that will be
readable for decades regardless of which AI company exists by then.

## Install

```bash
python3 -m venv .venv && source .venv/bin/activate
pip install -e .
```

## CLI

```bash
portmem remember "my favorite editor is neovim"
portmem remember "spent the afternoon debugging a flaky CI test, turned out to be a race condition in the cache warmup step"

portmem recall "what is my favorite editor"
portmem recall "anything about ci or testing"

portmem fact set self timezone MST
portmem fact get self timezone

portmem stats
portmem export backup.json   # facts + wiki index as portable JSON
                              # (vectors.db is binary -- copy the file directly for full portability)
```

Root directory defaults to `~/.portmem`; override with `--root <path>`
or `$PORTMEM_HOME`.

## MCP server (use it from any agent)

```bash
portmem-mcp                       # root = ~/.portmem
PORTMEM_HOME=/path portmem-mcp    # or set the env var
```

Add it to any MCP client's config, for example:

```json
{
  "mcpServers": {
    "portmem": {
      "command": "portmem-mcp",
      "env": { "PORTMEM_HOME": "/home/you/.portmem" }
    }
  }
}
```

Exposes five tools: `portmem_remember`, `portmem_recall`,
`portmem_set_fact`, `portmem_get_fact`, `portmem_stats`. Point every
agent's MCP config at the same `PORTMEM_HOME` and they share one
memory.

## Library

```python
from portmem import PortableMemory

mem = PortableMemory("~/.portmem")
mem.remember("my favorite editor is neovim")
result = mem.recall("what is my favorite editor")
print(result.as_text())
```

## On the wiki tier specifically

`portmem` writes a mechanical placeholder page when something looks
wiki-worthy (long enough, flagged `confidence: low, needs review`).
It deliberately does not try to fake real cross-referencing in code
-- that's a judgment call an LLM makes well and a regex makes badly.
Point a coding agent at `~/.portmem/wiki` directly (it's just
Karpathy's convention) and have it actually curate the pages: merge
duplicates, add `[[wikilinks]]`, flag contradictions. See the
`llm-wiki` pattern this follows for the full operations model
(ingest / query / lint).

## Status

MVP. Heuristic (regex) routing only -- an LLM-backed router with the
same interface (`route_write` / `route_read`) is the natural next
step for better fact extraction and smarter wiki-worthiness
decisions. Vector search is brute-force cosine in Python/numpy, fine
to tens of thousands of chunks; a real vector index is a drop-in
upgrade behind the same `VectorStore` interface if you outgrow that.
