"""PortableMemory: the single front door over all three tiers.

    mem = PortableMemory("~/.memport")
    mem.remember("my favorite editor is neovim")   # -> structured fact
    mem.remember("<a 500-word note about a project>")  # -> vector + wiki suggestion
    mem.recall("what is my favorite editor")        # -> checks the right tier(s)

Everything underneath is plain local files: ~/.memport/facts.db,
~/.memport/vectors.db, ~/.memport/wiki/*.md. Point a fresh agent, on
a fresh machine, at this one directory, and it has everything --
that's the entire portability story.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from pathlib import Path

from memport.chunking import chunk_text
from memport.router import HeuristicRouter
from memport.structured import Fact, StructuredStore
from memport.vector import Hit, VectorStore


@dataclass
class RecallResult:
    query: str
    facts: list[Fact] = field(default_factory=list)
    vector_hits: list[Hit] = field(default_factory=list)
    wiki_matches: list[tuple[str, str, str]] = field(default_factory=list)

    def is_empty(self) -> bool:
        return not (self.facts or self.vector_hits or self.wiki_matches)

    def as_text(self) -> str:
        """A single plain-text block an LLM can drop straight into context."""
        parts = []
        if self.facts:
            parts.append("Known facts:\n" + "\n".join(f"- {f.entity}.{f.key} = {f.value}" for f in self.facts))
        if self.vector_hits:
            parts.append(
                "Related memories:\n"
                + "\n".join(f"- ({h.score:.2f}) {h.text[:200]}" for h in self.vector_hits)
            )
        if self.wiki_matches:
            parts.append(
                "Wiki pages:\n"
                + "\n".join(f"- [{cat}/{slug}] {line[:150]}" for cat, slug, line in self.wiki_matches)
            )
        return "\n\n".join(parts) if parts else "(nothing found)"


class PortableMemory:
    def __init__(self, root: str | Path = "~/.memport", domain: str = "personal memory", embedder=None):
        self.root = Path(root).expanduser()
        self.root.mkdir(parents=True, exist_ok=True)
        self.structured = StructuredStore(self.root / "facts.db")
        self.vector = VectorStore(self.root / "vectors.db", embedder=embedder)

        # Lazy wiki import: avoids pulling in wiki machinery for callers
        # who only want fact/vector tiers.
        from memport.wiki import WikiStore

        self.wiki = WikiStore(self.root / "wiki", domain=domain)
        self.router = HeuristicRouter()

    # -- write path -----------------------------------------------------

    def remember(self, text: str, entity: str = "self", source: str = "chat") -> dict:
        """Route and store `text` across whichever tiers fit. Returns a
        summary of what was written, so a caller (or an MCP tool
        response) can show the user exactly what happened -- memory
        writes should never be invisible."""
        text = text.strip()
        if not text:
            return {"stored": False, "reason": "empty text"}

        decision = self.router.route_write(text)
        result: dict = {"stored": True, "facts_written": [], "vector_chunks": 0, "wiki_suggested": False}

        for fact in decision.facts:
            self.structured.set(fact.entity, fact.key, fact.value, source=source)
            result["facts_written"].append(f"{fact.entity}.{fact.key} = {fact.value}")

        if decision.stored_in_vector:
            chunks = chunk_text(text)
            self.vector.add_many(chunks, source=source)
            result["vector_chunks"] = len(chunks)

        if decision.suggest_wiki:
            result["wiki_suggested"] = True
            result["wiki_title_hint"] = decision.wiki_title_hint
            # Mechanical placeholder page -- flagged low-confidence since
            # no real cross-referencing/synthesis happened here. A calling
            # LLM (or the user, later) should revise it into a real page;
            # see wiki.py's docstring on why this module doesn't try to
            # fake that judgment itself.
            self.wiki.write_page(
                title=decision.wiki_title_hint or "untitled note",
                body=text + "\n\n*(auto-filed, confidence: low, needs review)*",
                category="queries",
                tags=["auto-filed"],
                source=source,
            )

        return result

    def set_fact(self, entity: str, key: str, value: str, source: str = "manual") -> None:
        """Bypass the router entirely -- for callers (an MCP tool, a
        form) that already know this is a structured fact."""
        self.structured.set(entity, key, value, source=source)

    # -- read path --------------------------------------------------------

    def recall(self, query: str, top_k: int = 5) -> RecallResult:
        plan = self.router.route_read(query)
        result = RecallResult(query=query)

        if plan.check_structured and plan.structured_hint:
            entity, key = plan.structured_hint
            fact = self.structured.get(entity, key)
            if fact:
                result.facts.append(fact)
            else:
                # Hint didn't match exactly -- fall back to a substring
                # search rather than reporting nothing.
                result.facts.extend(self.structured.search_keys(key))

        if plan.check_vector:
            result.vector_hits = self.vector.search(query, top_k=top_k)

        if plan.check_wiki:
            result.wiki_matches = self.wiki.search(query)[:top_k]

        return result

    def get_fact(self, entity: str, key: str) -> Fact | None:
        return self.structured.get(entity, key)

    # -- housekeeping -----------------------------------------------------

    def stats(self) -> dict:
        return {
            "root": str(self.root),
            "facts": self.structured.count(),
            "entities": self.structured.all_entities(),
            "vector_chunks": self.vector.count(),
            "vector_sources": self.vector.sources(),
            "wiki_pages": len(self.wiki.list_pages()),
        }

    def close(self) -> None:
        self.structured.close()
        self.vector.close()
