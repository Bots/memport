"""Chunking: split long text into overlapping windows for the vector
store. Simple paragraph-aware splitter -- good enough for memory-sized
text (notes, conversation turns, articles), not a general-purpose
document pipeline."""

from __future__ import annotations


def chunk_text(text: str, max_chars: int = 800, overlap: int = 100) -> list[str]:
    text = text.strip()
    if not text:
        return []
    if len(text) <= max_chars:
        return [text]

    paragraphs = [p.strip() for p in text.split("\n\n") if p.strip()]
    chunks: list[str] = []
    current = ""
    for para in paragraphs:
        if current and len(current) + len(para) + 2 > max_chars:
            chunks.append(current)
            # carry a tail of the previous chunk forward for continuity
            current = current[-overlap:] + "\n\n" + para if overlap else para
        else:
            current = f"{current}\n\n{para}" if current else para
    if current:
        chunks.append(current)

    # A single paragraph longer than max_chars still needs hard splitting.
    final: list[str] = []
    for c in chunks:
        if len(c) <= max_chars * 1.5:
            final.append(c)
            continue
        start = 0
        while start < len(c):
            end = start + max_chars
            final.append(c[start:end])
            start = end - overlap if overlap else end
    return final
