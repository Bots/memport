# memport

**BYOM: bring your own memory.** Switch models, switch agents, switch
providers next week, and you don't start over.

Every AI product you use is trying to own your memory. ChatGPT
remembers things about you inside ChatGPT. Claude remembers things
inside Claude. Switch tools and you re-explain everything, every
time, forever. `memport` is the opposite bet, the BYOM bet: your
memory is yours, portable, and tied to no model or vendor. It lives
in plain local files, not inside any one vendor's product, so any
agent (any model, any provider) you point at the same directory
picks up exactly where the last one left off.

Written in Go: the whole tool ships as a single static binary (no
cgo, `CGO_ENABLED=0` builds clean), which is a more honest match for
the portability pitch than a language needing a venv or an npm
install to even run. An earlier Python prototype is preserved in
`legacy-python/` for reference.

## What it actually is

Three storage tiers, one router deciding where things go:

| Tier | What it's for | How it's stored |
|---|---|---|
| **Structured** | Exact facts: preferences, settings, a person's email, a project's repo URL | SQLite table, key/value by entity (`modernc.org/sqlite`, pure Go, no cgo) |
| **Vector** | Fuzzy semantic recall: "what did I say about X" | SQLite + embeddings, brute-force cosine search |
| **Wiki** | Curated, cross-linked synthesis: pages worth reading, not just retrieving | Markdown files, [Karpathy's LLM-wiki convention](https://gist.github.com/karpathy/442a6bf555914893e9891c11519de94f) (`SCHEMA.md`, `index.md`, `log.md`) |

A heuristic router decides, per write, where something belongs:
"my favorite editor is neovim" becomes a structured fact (and still
gets embedded, as a safety net). A long note gets embedded and
flagged for a wiki page. Everything always lands in the vector tier
at minimum, so nothing is ever silently dropped just because the
heuristic missed a pattern.

## Automatic memory (nobody says "remember")

Wire memport into your agent once; after that it captures each turn
and recalls what's relevant before each reply, with no tool call and
nothing for you to say.

```bash
memport hooks install claude-code   # adds 3 hooks to ~/.claude/settings.json
memport hooks install hermes        # writes the Hermes memory-provider plugin
```

- **Claude Code**: `UserPromptSubmit` recalls relevant memories into
  the model's context, `Stop` captures the finished turn,
  `PreCompact` archives the transcript tail before compaction.
  Install only touches memport's own entries (it's idempotent, keeps
  your other hooks and settings, and saves the old file as
  `settings.json.memport-bak`); `memport hooks uninstall claude-code`
  takes them out again. `--dry-run` shows the result first.
- **Hermes**: the plugin (source in `integrations/hermes/memport`)
  does the same through Hermes's memory-provider hooks. Then run
  `hermes config set memory.provider memport` and restart Hermes.
- **Anything else** with lifecycle hooks: pipe text to the generic
  commands. Both read stdin and always exit 0, so a memory hiccup
  never breaks a turn.

  ```bash
  printf 'User: ...\n\nAssistant: ...' | memport hook capture --source myagent:<session>
  printf '<the new prompt>' | memport hook recall    # prints context, or nothing
  ```

- **MCP**: agents connected to `memport-mcp` save and recall on their
  own (the server's instructions tell them to); how diligent they are
  depends on the model.

Recall injects nothing when nothing relevant enough is found
(`--min-score`, default 0.25), rather than padding the prompt with
noise. A captured turn lands in the vector tier; it doesn't become a
structured fact.

### Safety: secrets, forgetting, pausing

Automatic capture means whatever gets pasted into a chat would be
stored. So:

- **Secrets are scrubbed before anything is stored**, on every path
  (CLI, hooks, MCP, web): API keys (Anthropic, OpenAI, GitHub,
  GitLab, AWS, Slack, Stripe, Google), JWTs, bearer tokens, private
  keys, passwords in URLs, `password=`/`api_key: "..."` style
  assignments, "my password is ..." and long random-looking strings.
  The context stays and the secret becomes `[REDACTED:<kind>]`.
  Ordinary hex (git SHAs, UUIDs, digests) and placeholders like
  `${TOKEN}` are left alone. It's pattern matching, so treat it as a
  safety net, not a guarantee.
- **Clean up what was stored before scrubbing existed**: `memport
  scrub --dry-run` lists what it would change (the report never
  repeats a secret), `memport scrub` applies it after backing up the
  originals to `<root>/backups/`. A wiki outside the root (your
  Obsidian vault via `MEMPORT_WIKI_PATH`) is only reported unless you
  pass `--wiki`.
- **See and delete what was captured**: `memport recent`, `memport
  forget <id>`, `memport forget --source <source>` (one whole agent
  session), `memport fact delete <entity> <key>`; or the web app's
  Captured page.
- **Pause**: `memport pause` stops automatic capture (hooks, `memport
  remember --auto`, agents' own MCP saves) until `memport resume`.
  Recall and storing things by hand keep working. The state is a
  `capture-paused` file in the memory root, so every process sees it.

## Embeddings: Ollama first, zero-dependency fallback always

`memport` tries [Ollama](https://ollama.com)'s local `/api/embed`
endpoint first (real neural embeddings, no API key, just a local
HTTP call to something you may already be running). If Ollama isn't
reachable or the model isn't pulled, it falls back automatically to
a pure-Go hashed bag-of-words embedder: zero dependencies, always
works, lower quality (catches shared vocabulary, not real meaning).

This was a deliberate choice over embedding ONNX inference directly
in the binary (`onnxruntime-go`, which needs cgo): delegating to
Ollama keeps the whole binary cgo-free and lets the embedding quality
upgrade independently of the tool itself. Pull an embedding model to
get better recall:

```bash
ollama pull nomic-embed-text
```

Check `memport stats` to see which embedder is actually active
(`ollama:nomic-embed-text` vs `hash-bow-fallback`).

## Why this matters

`memport` is built around BYOM (bring your own memory): the memory
stays fixed and portable, the model behind the agent is the thing
you swap freely. Point today's agent at `~/.memport`. Next month when
a better model ships, point *that* agent at the same directory. It
reads three files (schema, index, recent log) and the recent
facts/vectors tables, and it's caught up. The memory was never
inside the tool, and never tied to the model either. It was always
just files you own, in formats (SQLite, markdown) that will be
readable for decades regardless of which AI company or model exists
by then.

## Build

```bash
go build -o bin/memport ./cmd/memport
go build -o bin/memport-mcp ./cmd/memport-mcp
go build -o bin/memport-tui ./cmd/memport-tui
go build -o bin/memport-web ./cmd/memport-web

# fully static, no cgo anywhere in the dependency tree:
CGO_ENABLED=0 go build -o bin/memport ./cmd/memport
```

## Web UI

A local web frontend over the same `PortableMemory`, no logic
duplicated between it and the CLI/TUI/MCP server -- each handler just
calls the same methods. Binds to `127.0.0.1` only; this is a local
tool, not a hosted service.

```bash
memport-web                        # root = ~/.memport, http://127.0.0.1:7417
memport-web --root /path --addr 127.0.0.1:8080
MEMPORT_HOME=/path memport-web
```

`/` is a project landing page (what memport is, the three tiers,
the four interfaces, install) and the app itself lives at `/app`.
The app has a dashboard (stats, quick recall, entity chips, review
queue count), a Captured page (what agents stored, newest first, with
forget and pause/resume), recall, remember, a facts browser (with
delete), the wiki (browse,
filter, review/confirm the auto-filed queue) and a JSON export
download (`GET /api/export`, the same bundle `memport export`
writes). Searches and filters live in the URL (`/app#/recall?q=...`),
`/` focuses search, and the sidebar folds into a top bar on phones.
All screens are wired to the live API, pure black background with yellow used
sparingly as a trust signal (see Design below) rather than as
wallpaper. Design plan and rationale live in
`docs/web-frontend-plan.md`.

### Running it on a server (login)

On your own machine there's no login: it binds to `127.0.0.1` and
the OS user is the boundary. To host it (behind a TLS reverse proxy),
turn on the built-in password login:

```bash
memport-web hash-password                      # reads a password on stdin, prints a hash
export MEMPORT_WEB_PASSWORD_HASH='pbkdf2-sha256$...'
export MEMPORT_WEB_SESSION_KEY="$(openssl rand -base64 32)"   # optional: logins survive restarts
memport-web --addr 127.0.0.1:7417 --trust-proxy
```

With a hash set, only the landing page, `/login` and `/healthz` are
public; `/app` and all of `/api/` need a session (HttpOnly,
SameSite=Lax, HMAC-signed, 30 days). Five wrong passwords lock that
IP out for 15 minutes. memport-web refuses to listen on a
non-loopback address without a hash. Cross-site POSTs are refused
with or without a login. Server setup (container image, compose file, Caddy site
block) is in `docs/deploy.md` and `deploy/`.

### Design

True `#000000` background, flat colors, 1px hairline borders, no
gradients/shadows/glow, sharp corners. Space Grotesk (headings/UI)
and JetBrains Mono (every number, slug, fact, and raw-markdown view)
are self-hosted (`internal/webapi/static/fonts/`, OFL-licensed,
embedded in the binary) so the UI never makes an outbound network
call just to render text. Yellow is reserved for the single primary
action per screen and for "high confidence" wiki pills (confidence
literally is the color: gray outline -> yellow outline -> solid
yellow), not used as decoration elsewhere.



### Hosted mode (several people, one server)

`memport-web --hosted --data DIR --base-url https://...` serves many
accounts, each with its own memory: a waitlist, email + password
logins, a per-account storage quota, an admin page that sees emails
and sizes but no memory, and API tokens so hooks on other machines can
save to it (`memport hooks install claude-code --remote URL
--token-file FILE`). Backups: `memport-web admin backup`. Details,
including what's isolated and how it's tested: [docs/hosted.md](docs/hosted.md).

## TUI

A plain scrolling transcript, same look as the CLI output, no boxes
or dashboards -- just `> ` and whatever you type:

```bash
memport-tui                  # root = ~/.memport
memport-tui --root /path     # or pass --root
MEMPORT_HOME=/path memport-tui
```

Same grammar as the CLI, typed interactively instead of one process
per command:

```
> remember my favorite editor is neovim
fact(s) stored:
  self.favorite_editor = neovim
stored (1 chunk(s) embedded for semantic recall)

> recall what is my favorite editor
Known facts:
- self.favorite_editor = neovim

Related memories:
- (0.80) my favorite editor is neovim

> stats
> help
> quit
```

It's a thin shell over the exact same `memory.PortableMemory` the CLI
and MCP server use -- no separate code path, no behavior drift.

## CLI

```bash
memport remember "my favorite editor is neovim"
memport remember "spent the afternoon debugging a flaky CI test, turned out to be a race condition in the cache warmup step"

memport recall "what is my favorite editor"
memport recall "anything about ci or testing"

memport fact set self timezone MST
memport fact get self timezone

memport fact delete self timezone

memport recent                       # what's been stored, newest first, with ids
memport forget 42                    # delete one memory
memport forget --source hook:claude-code:<session>
memport pause / memport resume       # automatic capture off / on

memport stats
memport export backup.json   # facts + wiki index as portable JSON
                              # (vectors.db is binary -- copy the file directly for full portability)
```

`memport remember` is for storing something by hand; agents normally
capture on their own (see Automatic memory above).

Root directory defaults to `~/.memport`; override with `--root <path>`
or `$MEMPORT_HOME`.

## MCP server (use it from any agent)

```bash
memport-mcp                       # root = ~/.memport
memport-mcp --root /path          # or pass --root
MEMPORT_HOME=/path memport-mcp    # or set the env var
```

Add it to any MCP client's config, for example:

```json
{
  "mcpServers": {
    "memport": {
      "command": "/path/to/memport-mcp",
      "env": { "MEMPORT_HOME": "/home/you/.memport" }
    }
  }
}
```

Exposes five tools: `memport_remember`, `memport_recall`,
`memport_set_fact`, `memport_get_fact`, `memport_stats`. Point every
agent's MCP config at the same `MEMPORT_HOME` and they share one
memory.

## Library

```go
import "github.com/Bots/memport/internal/memory"

mem, _ := memory.Open("~/.memport", memory.Options{})
mem.Remember("my favorite editor is neovim", "", "")
result, _ := mem.Recall("what is my favorite editor", 5)
fmt.Println(result.AsText())
```

## On the wiki tier specifically

`memport` writes a mechanical placeholder page when something looks
wiki-worthy (long enough, flagged `confidence: low, needs review`).
It deliberately does not try to fake real cross-referencing in code
-- that's a judgment call an LLM makes well and a regex makes badly.
Point a coding agent at `~/.memport/wiki` directly (it's just
Karpathy's convention) and have it actually curate the pages: merge
duplicates, add `[[wikilinks]]`, flag contradictions.

## Status

MVP, rewritten in Go from an initial Python prototype (preserved in
`legacy-python/`). Heuristic (regex) routing only -- an LLM-backed
router with the same interface is the natural next step for better
fact extraction and smarter wiki-worthiness decisions. Vector search is brute-force cosine in plain Go, fine to tens of thousands of
chunks; a real vector index is a drop-in upgrade behind the same
`vectorstore.Store` interface if you outgrow that.

## License

MIT. See [LICENSE](LICENSE).
