# memport (Hermes memory provider)

Makes memport Hermes's memory: it records conversations and recalls them
automatically, with no tool call and nothing for you to say.

- After every non-trivial turn, the turn is captured in the background
  (`memport hook capture`).
- Before each reply, relevant memories are recalled and injected
  (`memport hook recall`). The recall for the next turn starts right after
  the current one ends, so it's usually ready instantly. Nothing is injected
  when nothing relevant enough is found.
- Before Hermes compresses its context, the last few messages are archived.

Secrets (API keys, tokens, passwords) are scrubbed by memport before
anything is stored. `memport pause` stops capture; `memport resume` turns it
back on. `memport recent` and `memport forget` show and delete what was
captured.

## Setup

```bash
memport hooks install hermes          # writes this plugin to $HERMES_HOME/plugins/memport
```

It also runs `hermes config set memory.provider memport` for you when
`hermes` is on your PATH (otherwise run that yourself). Restart Hermes
afterwards (memory providers don't hot-reload).
`memport hooks uninstall hermes` removes the plugin and unsets the
provider if it was memport.

The plugin finds `memport` on PATH, or set `MEMPORT_BIN` to its absolute
path. Memory lives in `~/.memport` (or `MEMPORT_HOME`) whichever Hermes
profile is active: one memory shared by every agent and profile is the
point.
