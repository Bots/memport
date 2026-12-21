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
picks up what the last one learned.

Written in Go: the whole tool ships as three small static binaries
(`memport`, `memport-mcp`, `memport-web`; no cgo, `CGO_ENABLED=0`
builds clean), which is a more honest match for
the portability pitch than a language needing a venv or an npm
install to even run.

## Quick start

1. **Get the binaries.** Download the archive for your system from
   [Releases](https://github.com/Bots/memport/releases/latest) (Linux,
   macOS, Windows; static, nothing else to install) and put
   `memport`, `memport-mcp` and `memport-web` on your `PATH`. Or, with
   Go: `go install github.com/Bots/memport/cmd/...@latest`.
   On macOS the binaries aren't signed, so clear the download flag
   once: `xattr -d com.apple.quarantine memport memport-mcp memport-web`.
   Each release lists SHA-256 checksums in `SHA256SUMS`.
2. **Give it real embeddings** (optional but recommended): install
   [Ollama](https://ollama.com), then `ollama pull nomic-embed-text`.
   Without it memport still works, but recall matches shared words
   instead of meaning.
3. **Wire it into your agent once:**
   `memport hooks install claude-code` (or `hermes`, or add
   `memport-mcp` to any MCP client; see below).
4. **Check what it captured:** `memport recent`, or `memport-web` and
   open http://127.0.0.1:7417.

Everything lives in `~/.memport` (set `MEMPORT_HOME` to move it). To
include your own notes in recall, set `MEMPORT_WIKI_PATH` to a
markdown folder, such as an Obsidian vault; memport reads it and only
changes a page when you ask (`memport confirm`, `memport scrub`).

## What it actually is

Two tiers, both plain files:

| Tier | What it's for | How it's stored |
|---|---|---|
| **Memories** | What happened in your sessions, found by meaning: "what did I say about X" | SQLite + local embeddings, brute-force cosine search |
| **Wiki** | Your own notes: pages worth reading, not just retrieving | A folder of markdown, such as an Obsidian vault (`MEMPORT_WIKI_PATH`) |

Everything an agent captures is scrubbed of secrets and stored as a
memory. Recall searches memories and the wiki together. memport
reads the wiki but never writes pages on its own: it holds the notes
you chose to keep. (Older versions filed a page for every long note;
`memport review` lists those, and `memport confirm` marks one as
checked.)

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
  does the same through Hermes's memory-provider hooks. The install
  also sets Hermes's `memory.provider` to memport (when `hermes` is on
  your `PATH`; it follows `HERMES_HOME`), so just restart Hermes.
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
noise. Notes saved on purpose (CLI, web, an agent's
`memport_remember`) rank a little above captured turns, so the note
that answers a question beats the turn that only asked it. It also
skips replies with nothing to look up ("ok", "yes, do that", "saved
it"), leaves out the asking session's own turns (the model already has
them), and only adds a wiki page when the line it shows matches the
prompt, not just one shared word somewhere on the page.

**What capture skips.** Not every turn is worth a memory, and junk
in the store pushes the right memory out of recall:

- replies that only say the assistant didn't know ("No idea...",
  "I don't know"), which would echo the question back above the
  real answer later;
- small talk ("yo" / "Hey, what do you need?");
- text pasted into the chat (logs, JSON dumps), replaced by a short
  note while the words around it are kept, and anything that's
  mostly symbols and digits;
- Claude Code's own recap when a session runs out of context;
- near-copies of a stored memory (with real embeddings: cosine 0.97
  or more, and no word the stored one lacks, so "Node 22" still
  replaces "Node 18").

`memport prune --dry-run` lists what in the store today's filters
would have skipped; `memport prune` moves it to the trash. It only
looks at automatic captures, never at notes saved on purpose.

**Facts from chats.** Captured turns are conversation: the line that
matters is often in the middle of a long reply. `memport distill`
hands each finished session's new turns to a language model
(`claude -p` on Haiku by default; `--cmd` or `MEMPORT_DISTILL_CMD`
for another) and stores the one-line facts it gives back as saved
notes, source `facts:<session>`, dated at the turns they came from.
`--dry-run` shows them without storing; progress is kept per store, so
the next run only reads new turns. It never runs on its own: it costs
model calls, and the turns go to that model. Recall leaves out a
session's own facts the same way it leaves out its own turns.

**Check recall on real prompts.** `memport replay <transcript.jsonl>`
runs every prompt of a Claude Code conversation through the recall
hook, as that session, and counts what it would have injected. Save a
baseline with `--save base.json`; after a change, `--compare base.json`
lists the prompts that got more or lost everything, and exits 1 when
the total grew over 10%. A text file of prompts, one per line, works
too. Pasted keys are scrubbed from the report.

**Check the wiring.** `memport doctor` reads every place an agent is
connected (Claude Code hooks and MCP, Hermes's plugin and MCP) and
reports which store each uses, failing when they differ: two stores
means what one agent saves, the others never see. It also flags old
binaries, a stale Hermes plugin, a server that doesn't answer,
keyword-only search, stale embeddings, token scope and token file
permissions.

### One memory across machines

Point every agent at a `memport-web` server instead of a local root:

```bash
memport hooks install claude-code --remote https://memport.example.com --token-file ~/.config/memport/capture-token
memport-mcp --remote https://memport.example.com --token-file ~/.config/memport/token
memport push --remote https://memport.example.com --token-file ~/.config/memport/token   # copy the laptop's memory up
```

Hermes reads `MEMPORT_REMOTE` and `MEMPORT_TOKEN_FILE` from
`~/.hermes/.env`. Hooks only need a **capture** token (save a turn,
get context for a prompt), which can't read or delete your memory if
it leaks; the MCP server needs a **full** one. Secrets are scrubbed
before anything leaves the machine. While the server can't be
reached, captures wait in `~/.local/state/memport/spool/` and go with
the next one that gets through. Recall also searches the wiki on the
machine (`MEMPORT_WIKI_PATH`), so your notes stay local and still come
up. `memport push` keeps each memory's source and date and skips
what the server already has.

### Bring what other assistants know

`memport import` reads another assistant's data export, so nothing
starts from zero:

```bash
memport import --dry-run chatgpt-export.zip     # what it found, what it would store
memport import chatgpt-export.zip               # ChatGPT: chats, saved memories, custom instructions
memport import claude-export.zip                # Claude.ai: chats and Claude's memory
memport import MyActivity.json                  # Gemini, from Google Takeout (My Activity > Gemini Apps)
memport import ~/.claude/projects               # Claude Code sessions from before the hooks were in
memport import --source chatgpt memories.txt    # any list of memories, one per line
memport import backup.json                      # a memport export
```

Get the exports here:
- **ChatGPT:** Settings > Data controls > Export data.
- **Claude.ai:** Settings > Privacy > Export data.
- **Gemini:** takeout.google.com, My Activity, Gemini Apps, as JSON.

Saved memories and custom instructions are stored as notes, which
recall ranks above chat. The ChatGPT export doesn't list its saved
memories outright, so they are rebuilt from the "remember this" calls
and the memory snapshots inside the chats. If you have the list from
Settings > Personalization > Manage memories, import that too.

Chats are stored the way a hook captures them: one turn at a time,
dated when it happened, with small talk and pasted dumps left out and
secrets scrubbed before anything leaves the machine. Only the branch
you last saw is kept, not regenerated answers. For Claude Code
sessions, turns the hook already captured are skipped, and running an
import again only adds what's new. `--since 2025-01-01` leaves out
older history, and `--remote URL --token-file FILE` imports into a
server (a full token: a capture token can't).

### Safety: secrets, forgetting, pausing

Automatic capture means whatever gets pasted into a chat would be
stored. So:

- **Secrets are scrubbed before anything is stored**, on every path
  (CLI, hooks, MCP, web): API keys (Anthropic, OpenAI, GitHub,
  GitLab, AWS, Slack, Stripe, Google, npm, Hugging Face, Twilio),
  JWTs, bearer tokens, private keys, passwords in URLs,
  `password=`/`api_key: "..."` style assignments, "my password is ..."
  and "the api key is ..." in plain words, and long random-looking
  strings.
  The context stays and the secret becomes `[REDACTED:<kind>]`.
  Ordinary hex on its own (git SHAs, UUIDs, digests) and placeholders like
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
  session); or the web app's
  Captured page.
- **Nothing disappears without a trace**: forgetting moves a memory
  to the trash, where it can be restored for 7 days (`memport trash`,
  `memport restore <id>`, or the Trash page). A forget log keeps every
  forget, restore and purge with the source, the first 80 characters
  and who did it (the web app, a token by name, the CLI, an agent, or
  prune), after the text itself is gone.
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

Settings, all optional:

- `MEMPORT_EMBED_MODEL`: another Ollama embedding model (default
  `nomic-embed-text`). After switching, `memport reembed` updates the
  memories saved under the old one.
- `MEMPORT_OLLAMA_URL`: where Ollama runs, such as
  `http://gpu-box:11434`. Without it memport uses Ollama's own
  `OLLAMA_HOST`, then `http://localhost:11434`.

**How recall ranks.** With Ollama, by meaning (cosine similarity).
With the fallback, by keywords (BM25: rare words count, common ones
don't, "deploys" matches "deploy"). The automatic recall hook only
injects a memory that stands out from the store's typical match for
that prompt and clears its 20 nearest rivals, by more when it shares
few words with the prompt, so an unrelated prompt gets nothing instead
of the five nearest memories. A short command
("merged", "push and open PR") only gets saved notes, never old chat
turns that answered the same command about something else. When two
chat turns answer the same question, the newer goes first unless the
older matches clearly better.
The recall exam in `internal/memory/testdata` has 198 questions in
three sets, including updated answers and facts buried in long turns;
measure a ranking change with
`MEMPORT_EVAL=1 go test ./internal/memory -run TestRecallEval -v`.
`recall_final` is for checking only: don't tune on it.

`memport stats` names the embedder in use, and when it fell back it
says why (Ollama not running, model not pulled). If Ollama is down for
a while, nothing goes missing: recall falls back to word matching over
every memory, and the ones saved meanwhile catch up to the real model
by themselves once Ollama is back.

Check `memport stats` to see which embedder is actually active
(`ollama:nomic-embed-text` vs `hash-bow-fallback`).

## Why this matters

`memport` is built around BYOM (bring your own memory): the memory
stays fixed and portable, the model behind the agent is the thing
you swap freely. Point today's agent at `~/.memport`. Next month when
a better model ships, point *that* agent at the same directory. It
reads the same memories and notes, and it's caught up. The memory was never
inside the tool, and never tied to the model either. It was always
just files you own, in formats (SQLite, markdown) that will be
readable for decades regardless of which AI company or model exists
by then.

## Build

```bash
go build -o bin/memport ./cmd/memport
go build -o bin/memport-mcp ./cmd/memport-mcp
go build -o bin/memport-web ./cmd/memport-web

# fully static, no cgo anywhere in the dependency tree:
CGO_ENABLED=0 go build -o bin/memport ./cmd/memport
```

## Web UI

A local web frontend over the same `PortableMemory`, no logic
duplicated between it and the CLI/MCP server -- each handler just
calls the same methods. Binds to `127.0.0.1` only; this is a local
tool, not a hosted service.

```bash
memport-web                        # root = ~/.memport, http://127.0.0.1:7417
memport-web --root /path --addr 127.0.0.1:8080
MEMPORT_HOME=/path memport-web
```

`/` is a project landing page (what memport is, how capture works,
install) and the app itself lives at `/app`.
The app has a dashboard (stats, quick recall, review queue count),
a Captured page (what agents stored, newest first, with forget and
pause/resume), a Trash page (restore, and the forget log), recall,
remember, the wiki (browse, filter,
review/confirm pages older versions filed) and a JSON export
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
--token-file FILE`, `memport-mcp --remote URL --token-file FILE`), and
`memport push` to move a laptop's memory up (see One memory across
machines above). `deploy/compose.hosted.yml` runs Ollama next to it, so
search on the server matches meaning, not just keywords. Backups:
`memport-web admin backup`. Details, including what's isolated and how
it's tested: [docs/hosted.md](docs/hosted.md).

## CLI

```bash
memport remember "my favorite editor is neovim"
memport remember "spent the afternoon debugging a flaky CI test, turned out to be a race condition in the cache warmup step"

memport recall "what is my favorite editor"
memport recall "anything about ci or testing"

memport recent                       # what's been stored, newest first, with ids
memport forget 42                    # to the trash, restorable for 7 days
memport forget --source hook:claude-code:<session>
memport trash                        # what's in the trash; --log for every forget/restore
memport restore 42
memport pause / memport resume       # automatic capture off / on

memport doctor                       # which store each agent uses, and what's stale
memport prune --dry-run              # old captures today's filters would skip
memport import chatgpt-export.zip   # ChatGPT, Claude.ai, Gemini exports, old transcripts, memory lists
memport distill --dry-run            # facts a model would pull from captured chats
memport replay <transcript.jsonl>    # what recall would inject for real prompts

memport stats
memport export backup.json           # every memory's text as JSON
memport reembed                      # after switching embedding models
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

Exposes four tools: `memport_remember`, `memport_recall` (each
result shows its `#id`, date and source), `memport_forget` (by id,
for when you ask an agent to forget something) and `memport_stats`.
Point every
agent's MCP config at the same `MEMPORT_HOME` and they share one
memory.

## Library

```go
import "github.com/Bots/memport/internal/memory"

mem, _ := memory.Open("~/.memport", memory.Options{})
mem.Remember("my favorite editor is neovim", "cli")
result, _ := mem.Recall("what is my favorite editor", 5)
fmt.Println(result.AsText())
```

## How it's put together

Every program, layer and file, with a diagram:
[docs/architecture.md](docs/architecture.md).

## Status

Vector search is brute-force cosine in plain Go, fine to tens of
thousands of memories; a real vector index is a drop-in upgrade
behind the same `vectorstore.Store` interface if you outgrow that.
Recall is only as good as the embedder: with Ollama's
`nomic-embed-text` it matches meaning, with the fallback it matches
shared words.

Upgrading from a version with the old "facts" tier: on first open,
each fact in `facts.db` becomes a memory and the file is renamed
`facts.db.imported` (kept, not deleted).

## License

MIT. See [LICENSE](LICENSE).
