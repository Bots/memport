"""Core behavior tests. Uses the real local embedder (fastembed) --
no mocks for the embedding path, since the router's semantic recall
behavior is the thing actually worth testing."""

from __future__ import annotations

import shutil
import tempfile

import pytest

from memport.chunking import chunk_text
from memport.memory import PortableMemory
from memport.router import HeuristicRouter


@pytest.fixture(scope="module")
def mem():
    tmp = tempfile.mkdtemp()
    m = PortableMemory(root=tmp, domain="test")
    yield m
    m.close()
    shutil.rmtree(tmp, ignore_errors=True)


def test_remember_my_x_is_y_becomes_structured_fact(mem):
    result = mem.remember("my favorite editor is neovim")
    assert result["facts_written"] == ["self.favorite_editor = neovim"]
    assert result["vector_chunks"] == 1  # still embedded too, not fact-only


def test_remember_entity_possessive_fact(mem):
    result = mem.remember("jane's email is jane@example.com")
    assert result["facts_written"] == ["jane.email = jane@example.com"]


def test_remember_short_unstructured_note_is_vector_only(mem):
    result = mem.remember("had a good run this morning")
    assert result["facts_written"] == []
    assert result["vector_chunks"] == 1
    assert result["wiki_suggested"] is False


def test_remember_long_note_suggests_wiki(mem):
    long_text = "a" * 50 + ". " + "b" * 300
    result = mem.remember(long_text)
    assert result["wiki_suggested"] is True
    assert mem.wiki.list_pages()  # a page actually got written


def test_set_fact_bypasses_router(mem):
    mem.set_fact("self", "timezone", "MST")
    fact = mem.get_fact("self", "timezone")
    assert fact is not None
    assert fact.value == "MST"


def test_recall_structured_fact_exact_lookup(mem):
    mem.set_fact("self", "favorite_number", "7")
    result = mem.recall("what is my favorite_number")
    assert any(f.value == "7" for f in result.facts)


def test_recall_semantic_match_ranks_relevant_higher(mem):
    mem.remember("the deploy pipeline uses github actions and runs on self-hosted runners")
    mem.remember("my dog needs to go to the vet next tuesday")
    result = mem.recall("tell me about the ci/cd setup", top_k=5)
    assert result.vector_hits
    top_texts = [h.text for h in result.vector_hits[:2]]
    assert any("pipeline" in t or "actions" in t for t in top_texts)


def test_recall_on_empty_store_does_not_crash():
    tmp = tempfile.mkdtemp()
    m = PortableMemory(root=tmp, domain="empty test")
    result = m.recall("anything at all")
    assert result.is_empty()
    assert result.as_text() == "(nothing found)"
    m.close()
    shutil.rmtree(tmp, ignore_errors=True)


def test_stats_reports_all_three_tiers(mem):
    stats = mem.stats()
    assert set(["root", "facts", "entities", "vector_chunks", "vector_sources", "wiki_pages"]) <= set(stats)
    assert stats["facts"] > 0
    assert stats["vector_chunks"] > 0


def test_chunking_short_text_passthrough():
    assert chunk_text("short") == ["short"]


def test_chunking_splits_long_text():
    long_text = "\n\n".join(f"paragraph {i} " + "x" * 100 for i in range(10))
    chunks = chunk_text(long_text, max_chars=300)
    assert len(chunks) > 1
    assert all(len(c) <= 300 * 1.5 for c in chunks)


def test_router_fact_extraction_patterns():
    router = HeuristicRouter()
    d = router.route_write("my timezone is MST")
    assert len(d.facts) == 1
    assert d.facts[0].entity == "self"
    assert d.facts[0].key == "timezone"
    assert d.facts[0].value == "MST"


def test_router_read_plan_for_possessive_query():
    router = HeuristicRouter()
    plan = router.route_read("jane's email")
    assert plan.check_structured is True
    assert plan.structured_hint == ("jane", "email")
