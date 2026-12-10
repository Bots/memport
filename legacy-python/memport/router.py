"""The router: decides where a new memory goes, and where a query
should look, across the three tiers.

Default behavior needs no API key and no LLM call -- cheap regex
heuristics catch the common "my X is Y" / "X's Y is Z" fact pattern
for the structured tier, length/shape decides whether something is
worth flagging for the wiki tier, and the vector tier is the
universal fallback: everything gets embedded and stored there
regardless, so nothing is ever silently dropped just because the
heuristic missed it.

This is intentionally conservative about the wiki tier: writing a
well cross-referenced wiki page is a judgment call that heuristics
make badly, so the router only *recommends* a wiki page (with a
draft title) rather than auto-writing shallow ones. An LLM-backed
router (swap in here later, same interface) can safely make that call
itself; a plain regex can't.
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field

_FACT_PATTERNS = [
    # "my favorite color is blue" / "remember my birthday is june 3rd"
    (re.compile(r"^(?:remember(?:\s+that)?[:,]?\s*)?my\s+([\w\s]{2,40}?)\s+is\s+(.+)$", re.IGNORECASE), "self"),
    # "jane's email is jane@x.com"
    (re.compile(r"^([\w][\w\s]{1,30}?)'s\s+([\w\s]{2,40}?)\s+is\s+(.+)$", re.IGNORECASE), None),
    # "remember: api_key = sk-..." / "set timezone = MST"
    (re.compile(r"^(?:remember[:,]?\s*|set\s+)?([\w\s]{2,30}?)\s*=\s*(.+)$", re.IGNORECASE), "self"),
]

WIKI_LENGTH_THRESHOLD = 280


@dataclass
class ExtractedFact:
    entity: str
    key: str
    value: str


@dataclass
class RoutingDecision:
    stored_in_vector: bool = True
    facts: list[ExtractedFact] = field(default_factory=list)
    suggest_wiki: bool = False
    wiki_title_hint: str = ""


@dataclass
class ReadPlan:
    check_structured: bool = False
    structured_hint: tuple[str, str] | None = None  # (entity, key) guess
    check_vector: bool = True
    check_wiki: bool = True


class HeuristicRouter:
    """No API key, no network call -- pure regex + length heuristics."""

    def route_write(self, text: str) -> RoutingDecision:
        text = text.strip()
        decision = RoutingDecision()

        for pattern, fixed_entity in _FACT_PATTERNS:
            m = pattern.match(text)
            if not m:
                continue
            if fixed_entity:
                key, value = m.group(1), m.group(2)
                entity = fixed_entity
            else:
                entity, key, value = m.group(1), m.group(2), m.group(3)
            decision.facts.append(
                ExtractedFact(
                    entity=entity.strip().lower().replace(" ", "_"),
                    key=key.strip().lower().replace(" ", "_"),
                    value=value.strip().rstrip("."),
                )
            )
            break  # first matching pattern wins

        if not decision.facts and len(text) >= WIKI_LENGTH_THRESHOLD:
            decision.suggest_wiki = True
            first_line = text.split("\n", 1)[0].strip()
            decision.wiki_title_hint = (first_line[:60] + "...") if len(first_line) > 60 else first_line

        return decision

    def route_read(self, query: str) -> ReadPlan:
        plan = ReadPlan()
        q = query.strip()

        m = re.match(r"^(?:what(?:'s| is)\s+)?my\s+([\w\s]{2,40}?)[\?]?$", q, re.IGNORECASE)
        if m:
            plan.check_structured = True
            plan.structured_hint = ("self", m.group(1).strip().lower().replace(" ", "_"))
            return plan

        m = re.match(r"^([\w][\w\s]{1,30}?)'s\s+([\w\s]{2,40}?)[\?]?$", q, re.IGNORECASE)
        if m:
            plan.check_structured = True
            plan.structured_hint = (
                m.group(1).strip().lower().replace(" ", "_"),
                m.group(2).strip().lower().replace(" ", "_"),
            )
            return plan

        return plan
