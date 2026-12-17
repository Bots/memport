# How memport is put together

The landing page shows the short version: a turn is captured, cleaned,
kept in one place, and recalled before the next reply. This is the
full map: every program, every layer a request passes through, and
every file.

```mermaid
flowchart TB
  subgraph entry["Entry points: one static Go binary each"]
    cli["memport<br/>CLI + agent hooks<br/>local, or --remote URL"]
    mcp["memport-mcp<br/>MCP over stdio<br/>remember · recall · forget · stats"]
    web["memport-web<br/>web UI + JSON API<br/>local, or --hosted"]
  end

  subgraph remote["Remote mode (hooks and MCP pointed at a server)"]
    spool["offline queue<br/>~/.local/state/memport/spool<br/>scrubbed, mode 600"]
    wiki["local wiki search<br/>MEMPORT_WIKI_PATH"]
  end

  subgraph hosted["Hosted mode only"]
    caddy["Caddy<br/>HTTPS"]
    signin["Sign-in<br/>PBKDF2 passwords · Google PKCE"]
    tokens["API tokens<br/>capture or full · SHA-256 hashed"]
    guards["Guards<br/>same-origin · limits · quotas"]
    accounts[("accounts.db<br/>users · sessions · tokens")]
    pool["Tenant pool<br/>one memory per account"]
  end

  subgraph core["Core: PortableMemory, shared by all three"]
    filter["filter<br/>no-answers · small talk<br/>pastes · symbol dumps"]
    redact["redact<br/>keys · tokens · passwords"]
    chunk["chunk<br/>800 chars, 100 overlap"]
    embed["embed<br/>current model"]
    dedup["near-copy check<br/>cosine ≥ 0.97"]
    store["store<br/>vector + source + time"]
    recall["recall<br/>closest memories + notes<br/>saved notes rank above captures"]
  end

  subgraph files["Storage: plain files"]
    vectors[("vectors.db<br/>SQLite, pure Go<br/>memories · trash · forget log")]
    notes[("notes folder<br/>markdown wiki")]
    paused["capture-paused<br/>flag file"]
    ollama["Ollama nomic-embed-text<br/>else hash fallback"]
  end

  cli -- "--remote" --> spool --> caddy
  mcp -- "--remote" --> caddy
  cli -.-> wiki
  mcp -.-> wiki
  web --> caddy --> signin & tokens --> guards --> pool
  signin & tokens --- accounts
  cli --> filter
  mcp --> filter
  pool --> filter
  filter --> redact --> chunk --> embed --> dedup --> store --> vectors
  embed --- ollama
  recall --- vectors
  recall --- notes
```

## Entry points

- **`memport`** is the command line and what agent hooks call
  (`memport hook claude-code ...`, `memport hook capture`, `memport hook
  recall`). It also has `doctor`, `prune`, `trash`, `restore`, `push`,
  `scrub` and `reembed`.
- **`memport-mcp`** gives MCP agents `memport_remember`,
  `memport_recall`, `memport_forget` and `memport_stats`.
- **`memport-web`** is the browser app and its JSON API. Locally it binds
  to 127.0.0.1; with `--hosted` it serves many accounts.

All three call the same `PortableMemory`, so the CLI, MCP and web can't
behave differently.

## Remote mode

With `--remote URL --token-file FILE`, hooks and `memport-mcp` talk to a
`memport-web` server instead of a local folder.

- **Tokens.** Hooks only need a **capture** token, which can call
  nothing but `POST /api/hook/capture` and `POST /api/hook/recall`. If
  it leaks, it can't list, export or delete anything. MCP needs a
  **full** token.
- **Offline queue.** When the server can't be reached (network error,
  5xx, 429), a capture is written, already scrubbed, to
  `~/.local/state/memport/spool/<server>/` and sent with the next
  capture that gets through. Entries are claimed by renaming, so two
  agents flushing at once never send one twice. A refusal (401, 403)
  isn't queued.
- **Local wiki.** Recall also searches the wiki on the machine
  (`MEMPORT_WIKI_PATH`) and merges its pages in, and it still answers
  from there when the server is down.

## Hosted mode

When `memport-web --hosted` serves several people, each request passes:

- **Caddy**, which handles HTTPS;
- **sign-in**, by password (PBKDF2) or Google (PKCE);
- **API tokens**, stored only as SHA-256 hashes;
- **guards**, which turn away cross-site requests, oversized uploads,
  repeated wrong passwords and accounts over their storage quota.

`accounts.db` records who has an account, never what they remember. The
**tenant pool** opens a separate memory folder for each account. The
server can run Ollama next to it (`deploy/compose.hosted.yml`), so
search there matches meaning too.

## Core

What happens to a turn, in order:

1. **Filter.** Replies that only say the assistant didn't know, small
   talk, Claude Code's context summaries and background-task
   notifications aren't captured. Pasted blocks are replaced by a short
   note, and text that's mostly symbols is dropped.
2. **Redact.** API keys, tokens, JWTs, private keys, passwords and
   server logins become `[REDACTED:<kind>]`.
3. **Chunk.** Long text is split into pieces of about 800 characters
   that overlap by 100, so no thought is cut in half.
4. **Embed.** Each piece becomes a vector from the current model.
5. **Near-copy check.** With a real model, a piece within cosine 0.97
   of a stored one is skipped.
6. **Store.** The vector is written with its source and time.

**Recall** runs the other way: it embeds the prompt, finds the closest
memories (by meaning with Ollama, by BM25 keywords with the fallback)
and any matching notes. Notes saved on purpose rank a little above
captured turns. The automatic hook only injects memories that stand out
from the store's typical match, so an unrelated prompt gets nothing.

## Storage

Ordinary files you can copy, back up or delete:

- **`vectors.db`** (SQLite, pure Go, no cgo): memories, the **trash**
  (forgotten memories, restorable for 7 days, then purged) and the
  **forget log** (every forget, restore and purge, with who did it).
- **The notes folder**: a markdown wiki, such as an Obsidian vault.
- **`capture-paused`**: a flag file every program checks.

Embeddings come from Ollama when it's running, otherwise from a hashed
bag-of-words fallback, so memport always works. Memories saved during
an outage catch up to the real model once Ollama is back.

## Keeping it healthy

- **`memport doctor`** reads every place an agent is connected and fails
  when they use different stores. It also flags stale binaries and
  plugins, a server that doesn't answer, keyword-only search, stale
  embeddings, queued captures, token scope and token file permissions.
- **`memport prune`** applies today's filters to captures stored
  before them, and moves what it finds to the trash.

## Backups (hosted)

Each night the server snapshots every account (`memport-web admin
backup`, SQLite `VACUUM INTO`). A backup machine connects over SSH with
a key that can do one thing only: download the newest snapshot. It
stores it encrypted with restic, so the server never holds the backup
copy and the backup machine never needs access to anything else.
