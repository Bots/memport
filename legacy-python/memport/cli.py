"""CLI: memport remember / recall / fact / stats / export.

    memport remember "my favorite editor is neovim"
    memport recall "what is my favorite editor"
    memport fact set self timezone MST
    memport fact get self timezone
    memport stats
    memport export backup.json
"""

from __future__ import annotations

import argparse
import json
import os
import sys

from memport.memory import PortableMemory


def _root_from_args(args: argparse.Namespace) -> str:
    return args.root or os.environ.get("MEMPORT_HOME", "~/.memport")


def cmd_remember(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    result = mem.remember(args.text, entity=args.entity, source=args.source)
    print(json.dumps(result, indent=2))
    mem.close()


def cmd_recall(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    result = mem.recall(args.query, top_k=args.top_k)
    print(result.as_text())
    mem.close()


def cmd_fact_set(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    mem.set_fact(args.entity, args.key, args.value)
    print(f"stored: {args.entity}.{args.key} = {args.value}")
    mem.close()


def cmd_fact_get(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    fact = mem.get_fact(args.entity, args.key)
    if fact is None:
        print(f"no fact found for {args.entity}.{args.key}", file=sys.stderr)
        sys.exit(1)
    print(fact.value)
    mem.close()


def cmd_stats(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    print(json.dumps(mem.stats(), indent=2))
    mem.close()


def cmd_export(args: argparse.Namespace) -> None:
    mem = PortableMemory(root=_root_from_args(args))
    bundle = {
        "facts": [
            {"entity": f.entity, "key": f.key, "value": f.value, "source": f.source, "updated": f.updated}
            for entity in mem.structured.all_entities()
            for f in mem.structured.entity_facts(entity)
        ],
        "vector_chunk_count": mem.vector.count(),
        "wiki_pages": mem.wiki.list_pages(),
        "root": str(mem.root),
    }
    with open(args.path, "w") as f:
        json.dump(bundle, f, indent=2)
    print(f"exported facts + wiki index to {args.path} "
          f"(vector embeddings stay in {mem.root / 'vectors.db'} -- copy that file too for full portability)")
    mem.close()


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="memport", description="Portable memory for LLMs.")
    parser.add_argument("--root", default=None, help="memory root dir (default: $MEMPORT_HOME or ~/.memport)")
    sub = parser.add_subparsers(dest="command", required=True)

    p = sub.add_parser("remember", help="store something, auto-routed across tiers")
    p.add_argument("text")
    p.add_argument("--entity", default="self")
    p.add_argument("--source", default="cli")
    p.set_defaults(func=cmd_remember)

    p = sub.add_parser("recall", help="look up relevant prior memory")
    p.add_argument("query")
    p.add_argument("--top-k", type=int, default=5)
    p.set_defaults(func=cmd_recall)

    p = sub.add_parser("fact", help="direct structured-fact access")
    fact_sub = p.add_subparsers(dest="fact_command", required=True)
    fs = fact_sub.add_parser("set")
    fs.add_argument("entity")
    fs.add_argument("key")
    fs.add_argument("value")
    fs.set_defaults(func=cmd_fact_set)
    fg = fact_sub.add_parser("get")
    fg.add_argument("entity")
    fg.add_argument("key")
    fg.set_defaults(func=cmd_fact_get)

    p = sub.add_parser("stats", help="show what's stored, and where")
    p.set_defaults(func=cmd_stats)

    p = sub.add_parser("export", help="dump facts + wiki index to a portable JSON bundle")
    p.add_argument("path")
    p.set_defaults(func=cmd_export)

    return parser


def main() -> None:
    parser = build_parser()
    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
