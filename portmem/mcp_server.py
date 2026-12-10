"""MCP server: exposes PortableMemory as native tools for any
MCP-compatible agent (Claude Desktop, Claude Code, etc). Point every
agent you use at the same --root directory and they all share one
memory, regardless of which model is behind them -- that's the whole
point of calling this "portable."

Run directly:
    portmem-mcp                      # root = ~/.portmem
    PORTMEM_HOME=/path portmem-mcp   # or pass --root

Add to an MCP client config (example, Claude Desktop style):
    {
      "mcpServers": {
        "portmem": {
          "command": "portmem-mcp",
          "env": {"PORTMEM_HOME": "/home/you/.portmem"}
        }
      }
    }
"""

from __future__ import annotations

import argparse
import os

from mcp.server.mcpserver import MCPServer

from portmem.memory import PortableMemory

mcp = MCPServer(
    name="portmem",
    instructions=(
        "Portable, local-first memory for LLMs. Call portmem_remember after "
        "learning anything worth keeping about the user or their projects. "
        "Call portmem_recall before answering anything that might depend on "
        "prior context. The memory is plain local files, shared across every "
        "agent pointed at the same root, so it survives switching models."
    ),
)

_mem: PortableMemory | None = None


def _get_mem() -> PortableMemory:
    global _mem
    if _mem is None:
        root = os.environ.get("PORTMEM_HOME", "~/.portmem")
        _mem = PortableMemory(root=root)
    return _mem


@mcp.tool()
def portmem_remember(text: str, entity: str = "self", source: str = "agent") -> dict:
    """Store something worth remembering. The router decides whether it
    becomes a structured fact, a vector-searchable memory, or both;
    everything is always at least embedded for later semantic recall.

    Args:
        text: the thing to remember, in plain language (e.g. "my timezone
            is MST" or a longer note about a project/person).
        entity: who/what this is about if known (defaults to "self").
        source: a short label for where this came from (e.g. "chat",
            the name of a document, etc).
    """
    return _get_mem().remember(text, entity=entity, source=source)


@mcp.tool()
def portmem_recall(query: str, top_k: int = 5) -> str:
    """Look up prior memory relevant to a query. Checks structured facts
    for direct lookups, the vector store for semantic matches, and the
    wiki for any synthesized pages on the topic. Returns a single
    plain-text block ready to drop into context.

    Args:
        query: what you want to recall (a question or topic).
        top_k: max number of vector/wiki matches to include.
    """
    return _get_mem().recall(query, top_k=top_k).as_text()


@mcp.tool()
def portmem_set_fact(entity: str, key: str, value: str) -> str:
    """Set a structured fact directly, bypassing the router. Use this
    when you already know it's an exact fact (e.g. a preference, a
    setting) rather than free text that needs routing.
    """
    _get_mem().set_fact(entity, key, value, source="mcp-explicit")
    return f"stored: {entity}.{key} = {value}"


@mcp.tool()
def portmem_get_fact(entity: str, key: str) -> str:
    """Look up one structured fact by exact entity + key."""
    fact = _get_mem().get_fact(entity, key)
    if fact is None:
        return f"no fact found for {entity}.{key}"
    return f"{entity}.{key} = {fact.value} (source: {fact.source}, updated: {fact.updated})"


@mcp.tool()
def portmem_stats() -> dict:
    """Report how much is stored in each memory tier, and where the
    files live on disk (useful for confirming portability -- these
    paths are everything; copy them and the memory moves with them).
    """
    return _get_mem().stats()


def main() -> None:
    parser = argparse.ArgumentParser(description="portmem MCP server")
    parser.add_argument("--root", default=None, help="memory root dir (default: $PORTMEM_HOME or ~/.portmem)")
    args = parser.parse_args()
    if args.root:
        os.environ["PORTMEM_HOME"] = args.root
    mcp.run()


if __name__ == "__main__":
    main()
