# memport-web: plan

A local web UI for memport. Same philosophy as the CLI/TUI/MCP server:
one `PortableMemory`, no behavior drift, ships inside the single
static binary. No npm install required to run it.

## Why this shape

memport's whole pitch is "plain local files, no vendor, no server
you don't control." A web frontend has to not contradict that:

- Binds to `127.0.0.1` by default. Not a hosted product, not meant
  to be exposed on a network without the user deliberately choosing
  to (reverse proxy + auth is on them, documented, not assumed).
- Frontend assets are `go:embed`-ed into `memport-web`, same as the
  rest of the toolchain. No build step, no npm, no node_modules.
  Vanilla HTML/CSS/JS, hand-written, not a framework scaffold.
- Talks to the exact same `memory.PortableMemory` the CLI, TUI, and
  MCP server use. New code is a thin HTTP layer over it, not a
  fourth copy of the logic.

## Architecture

```
cmd/memport-web/main.go      flag parsing (--root, --addr, --wiki-path),
                              mirrors memport-mcp/-tui conventions
                              (MEMPORT_HOME, MEMPORT_WIKI_PATH env vars)

internal/webapi/
  handlers.go                 JSON REST handlers over PortableMemory
  routes.go                   mux wiring
  static.go                   //go:embed static/* -> http.FileServer
  static/
    index.html
    app.js                    vanilla JS, small hand-rolled router
    styles.css                hand-written, no Tailwind/Bootstrap
```

Build:
```
go build -o bin/memport-web ./cmd/memport-web
memport-web --root ~/.memport --addr 127.0.0.1:7417
```

## API surface (JSON, same-origin, no CORS needed)

  GET  /api/stats
  POST /api/remember          {text, entity?, source?}      -> RememberResult
  GET  /api/recall?q=&k=      ->  RecallResult (facts / vector hits / wiki matches)
  GET  /api/facts?entity=     ->  list of facts (needs a small additive
                                   Structured.AllFacts()/ListByEntity() --
                                   today's store only has Get/SearchKeys;
                                   this is new, non-breaking surface, not
                                   a behavior change to existing tiers)
  POST /api/facts              {entity, key, value, source}
  GET  /api/wiki/pages         ->  category, slug, title, tags, confidence
  GET  /api/wiki/pages/:cat/:slug  ->  frontmatter + rendered body
  GET  /api/wiki/review        ->  unreviewed (auto-filed) queue
  POST /api/wiki/confirm       {category, slug}
  POST /api/wiki/curate        {dry_run}   (phase 2, needs Ollama chat client)
  GET  /api/export             streams export.json

Every handler is a thin wrapper: parse request, call the same
`PortableMemory` method the CLI uses, marshal the result. No parallel
logic path to drift out of sync.

## Screens

1. Dashboard
   Facts count, entities, vector chunk count + sources, wiki page
   count, active embedder (ollama:nomic-embed-text vs
   hash-bow-fallback, called out clearly since it affects recall
   quality), stale-model-chunks warning if nonzero.

2. Recall
   One search box, mirrors the CLI/TUI grammar exactly ("recall what
   is my favorite editor"). Results grouped: Known facts / Related
   memories (with cosine score) / Wiki pages. No infinite-scroll
   feed, just the same three-tier answer the terminal gives you.

3. Remember
   Text box + optional entity/source. Submits, then shows exactly what
   happened: facts written, vector chunks embedded, wiki page
   suggested (with the low-confidence flag visible, so it's clear
   nothing was silently promoted to "fact").

4. Facts
   Table, entity.key = value, filterable by entity, inline edit (goes
   through the same SetFact path as `memport fact set`).

5. Wiki
   Left: category tree (entities / concepts / comparisons / queries).
   Right: rendered markdown, frontmatter shown as metadata chips
   (confidence, tags, sources, updated date). [[wikilinks]] render as
   clickable internal links. Raw markdown toggle for anyone who wants
   the literal file.

6. Review
   The auto-filed queue (`memport review`'s web twin). Each entry:
   title, excerpt, a Confirm button (-> human-confirmed, same one-way
   door as the CLI: review/curate tops out at "medium", only Confirm
   reaches "high"). Curate (LLM pass) is a stretch goal, gated behind
   Ollama being reachable, not required for v1.

Global shell: thin sidebar (Dashboard / Recall / Remember / Facts /
Wiki / Review), root path + embedder badge in the corner. No top nav
bar duplicating the sidebar, no breadcrumb theater.

## Visual design

Dark mode only for v1, true black, not the usual "#0a0a0a is basically
black" dodge:

  bg base         #000000   true black
  bg raised       #0A0A0A   cards / panels, barely lifted
  border          #1F1F1F   1px hairlines, no shadows anywhere
  text primary    #EDEDED   off-white (pure #fff reads harsh on #000)
  text secondary  #8A8A8A
  accent yellow   #F2C100   primary accent, used sparingly
  accent bright   #FFDE59   hover/active state only
  accent dim      #4A3C00   subtle borders/backgrounds that need to
                            read as "yellow family" without shouting

Rules to keep it from reading as an AI-generated template:

  - No gradients, no glassmorphism, no drop shadows, no glow. Flat
    color + 1px hairline borders do all the separation work.
  - Sharp-ish corners (1-2px radius max), not the rounded-2xl-on-
    everything look every shadcn/Tailwind starter defaults to.
  - Yellow is a signal, not wallpaper: solid yellow is reserved for
    the single primary action per screen and for "high confidence"
    wiki pills. Everywhere else it's an outline, an underline, or a
    4px accent bar. If yellow is on more than ~10% of a screen's
    pixels, pull it back.
  - Confidence pills double as the yellow-usage logic: low = gray
    outline, medium = yellow outline, high = solid yellow bg / black
    text. Color literally encodes trust instead of decorating.
  - Typography: a grotesk sans for headings/UI (Space Grotesk or
    Archivo, not Inter, which is the single most "AI template" font
    alive right now), monospace (JetBrains Mono) for every number,
    slug, key=value fact, and raw markdown view -- ties the web UI's
    identity back to the terminal/TUI heritage instead of looking
    like a generic SaaS dashboard.
  - No emoji, no cartoon icons. If an icon is needed, a plain 1px-
    stroke line glyph or nothing (text label) instead.
  - Motion: 100-150ms linear/ease-out only, no bounce, no scale-pop,
    no confetti on "Confirm."
  - Favicon/wordmark: literally the TUI's `> ` prompt caret in yellow
    on black. Cheap, on-brand, not a generated logo.

## Tech stack decision

Vanilla HTML/CSS/JS, embedded via `go:embed`, fetch() against the
JSON API above. No React/Vite/Tailwind.

Considered and rejected for v1:
  - React/Vite SPA: closest to "polished SaaS app" look out of the
    box, but needs an npm build step (contradicts "ships as a single
    static binary, no npm install to even run"), and defaulting to
    shadcn/Tailwind primitives is exactly the visual fingerprint this
    is trying to avoid.
  - htmx + Go templates: reasonable middle ground, revisit if the
    vanilla JS router starts feeling like reinvented htmx. Not
    necessary for the screen count above.

## Build order (phases)

  1. internal/webapi + cmd/memport-web: stats, recall, remember,
     facts read/write, static file serving. Prove the loop end to
     end with the plainest possible HTML, no styling yet.
  2. Wiki browse + review/confirm endpoints and screens.
  3. Design pass: apply the black/yellow system above across all
     screens, ship the real styles.css.
  4. Stretch: curate (LLM pass) in the UI, export download, optional
     shared-secret `--token` flag for anyone who wants LAN access.

Each phase is its own PR against main, same as the existing curation
and TUI work.
