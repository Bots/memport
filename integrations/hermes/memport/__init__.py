"""Hermes memory provider plugin for memport (github.com/Bots/memport).

Records and recalls automatically through Hermes's MemoryProvider hooks; no
tool call needed:

  - sync_turn()        after every non-trivial completed turn, captures it via
                       `memport hook capture` in a background thread.
  - queue_prefetch() / prefetch()
                       recall relevant memories via `memport hook recall`
                       before each reply. queue_prefetch warms a cache right
                       after a turn ends so the next prefetch() is instant.
  - on_pre_compress()  archives the transcript tail before Hermes compresses.

Text goes to memport on stdin, never on the command line (keeps it out of
process listings and argv limits). memport scrubs secrets before storing,
honours `memport pause`, and prints nothing when nothing relevant is found.

Installed by `memport hooks install hermes`. Defaults to the shared
~/.memport root whichever Hermes profile is active: that is the point of
bring-your-own-memory. Override with $MEMPORT_HOME.
"""

from __future__ import annotations

import logging
import os
import shutil
import subprocess
import threading
from pathlib import Path
from typing import Any, Optional

from agent.memory_provider import MemoryProvider, is_trivial_prompt, spawn_context_thread
from agent.secret_scope import get_secret

logger = logging.getLogger(__name__)

_CAPTURE_TIMEOUT = 15.0   # background thread; never blocks a turn
_RECALL_TIMEOUT = 4.0     # prefetch() must stay fast on a cache miss
_MAX_CHARS = 4000         # memport also caps this; keep the pipe small


def _find_binary() -> Optional[str]:
    env_path = get_secret("MEMPORT_BIN")
    if env_path and Path(env_path).is_file():
        return env_path
    return shutil.which("memport")


class MemportProvider(MemoryProvider):
    """Automatic capture + recall via the memport CLI."""

    @property
    def name(self) -> str:
        return "memport"

    def is_available(self) -> bool:
        return _find_binary() is not None

    def unavailable_reason(self) -> str:
        return (
            "memport binary not found. Put `memport` on PATH or set MEMPORT_BIN "
            "to its absolute path."
        )

    def initialize(self, session_id: str, **kwargs) -> None:
        self._binary = _find_binary()
        self._root = get_secret("MEMPORT_HOME", str(Path.home() / ".memport"))
        self._wiki_path = get_secret("MEMPORT_WIKI_PATH", "")
        self._session_id = session_id
        self._cache_lock = threading.Lock()
        self._cache: dict[str, str] = {}

    def get_tool_schemas(self) -> list[dict[str, Any]]:
        return []

    # -- internals ------------------------------------------------------

    def _run(self, args: list[str], stdin: str, timeout: float) -> str:
        if not self._binary:
            return ""
        env = dict(os.environ)
        if self._wiki_path:
            env["MEMPORT_WIKI_PATH"] = self._wiki_path
        try:
            proc = subprocess.run(
                [self._binary, "hook", *args, "--root", self._root],
                input=stdin[:_MAX_CHARS], capture_output=True, text=True,
                timeout=timeout, env=env,
            )
        except Exception:
            logger.debug("memport hook %s failed", args[0], exc_info=True)
            return ""
        if proc.returncode != 0:
            logger.debug("memport hook %s exited %s: %s", args[0], proc.returncode, proc.stderr.strip())
            return ""
        return proc.stdout.strip()

    def _recall(self, query: str, session_id: str = "") -> str:
        args = ["recall", "--top-k", "5"]
        sid = session_id or self._session_id
        if sid:
            # this session's turns are already in Hermes's context
            args += ["--skip-source", f"hermes:{sid}"]
        return self._run(args, query, _RECALL_TIMEOUT)

    # -- automatic capture ------------------------------------------------

    def sync_turn(self, user_content: str, assistant_content: str, *,
                  session_id: str = "", messages=None, turn_author=None) -> None:
        if is_trivial_prompt(user_content) and is_trivial_prompt(assistant_content):
            return
        text = f"User: {(user_content or '').strip()}\n\nAssistant: {(assistant_content or '').strip()}"
        source = f"hermes:{session_id or self._session_id}"

        def _capture() -> None:
            self._run(["capture", "--source", source], text, _CAPTURE_TIMEOUT)

        spawn_context_thread(_capture, name="memport-capture").start()

    def on_pre_compress(self, messages: list[dict[str, Any]]) -> str:
        try:
            tail = messages[-6:]
            text = "\n".join(
                f"{m.get('role', '?')}: {str(m.get('content', ''))[:600]}" for m in tail
            )
        except Exception:
            return ""
        if not text.strip():
            return ""

        def _archive() -> None:
            self._run(["capture", "--source", "hermes:pre-compress"], text, _CAPTURE_TIMEOUT)

        spawn_context_thread(_archive, name="memport-pre-compress").start()
        return ""

    # -- automatic recall -------------------------------------------------

    def prefetch(self, query: str, *, session_id: str = "") -> str:
        if is_trivial_prompt(query):
            return ""
        with self._cache_lock:
            cached = self._cache.pop(session_id, None)
        if cached is not None:
            return cached
        return self._recall(query, session_id)

    def queue_prefetch(self, query: str, *, session_id: str = "") -> None:
        if is_trivial_prompt(query):
            return

        def _warm() -> None:
            text = self._recall(query, session_id)
            if text:
                with self._cache_lock:
                    self._cache[session_id] = text

        spawn_context_thread(_warm, name="memport-prefetch").start()

    # -- config (no secrets, only local paths) ----------------------------

    def get_config_schema(self) -> list[dict[str, Any]]:
        return [
            {
                "key": "root",
                "description": "memport memory root (shared across agents/profiles by design)",
                "required": False,
                "default": str(Path.home() / ".memport"),
                "type": "text",
                "env_var": "MEMPORT_HOME",
            },
            {
                "key": "binary_path",
                "description": "Absolute path to the memport binary, if not on PATH",
                "required": False,
                "default": "",
                "type": "text",
                "env_var": "MEMPORT_BIN",
            },
        ]
