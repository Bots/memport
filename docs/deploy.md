# Deploying memport-web to memport.botsone.dev

Status: **plan only, nothing deployed.** Every step that touches DNS,
the server or the Documint repo needs the owner's go-ahead first.

## What goes public

| Path | Who can see it |
|---|---|
| `/` landing page, its CSS/JS, fonts, favicon | anyone |
| `/login`, `/healthz` | anyone |
| `/app`, `/app.js`, everything under `/api/` | logged-in only |

memport-web serves your private memory (facts, vectors, wiki), so the
app and API are private by default: anything not on the public list
redirects to `/login` (pages) or answers `401` (API). The login is
built into memport-web itself, so it doesn't depend on a proxy rule
being right. memport-web refuses to listen on a non-loopback address
without a password hash.

## The server, as found (read-only look, 2026-12-12)

- Hetzner Cloud CX23, Helsinki, `135.181.204.214`, Ubuntu 26.04.1,
  **x86_64**, 4 GB RAM (about 2.2 GB available), disk 84% used
  (6.1 GB free; 24 GB of that disk is Documint's reclaimable Docker
  build cache).
- Everything runs in Docker. No host Caddy or nginx.
  - `documint-app-1`: Documint, `expose 3100`.
  - `documint-caddy-1` (`caddy:2`): **owns ports 80/443**, TLS for
    documint.botsone.dev, Caddyfile bind-mounted from
    `/opt/documint/Caddyfile`, network `documint_default`.
  - `documint-runner`: Forgejo runner (label `documint-vps`) that
    deploys Documint over SSH. memport doesn't use it.
- SSH user `deploy`: in the `docker` group, **no sudo**. So it's
  containers, not systemd units or host packages.
- Documint's `scripts/deploy.sh`:
  - **copies the repo's Caddyfile over `/opt/documint/Caddyfile` on
    every deploy**,
  - runs `compose up -d` (never `down`, so the `documint_default`
    network persists),
  - runs `docker image prune -f` (dangling images only; a tagged
    `memport-web:<sha>` image is safe).
- DNS: `documint.botsone.dev` -> `135.181.204.214`. `memport.botsone.dev`
  has no record yet, and there's no wildcard.

## Shape

```
internet --443--> documint-caddy-1 --(documint_default network)--> memport:7417
                     |                                               |
                     +-- documint.botsone.dev -> app:3100            +-- volume memport_data -> /data
                     +-- memport.botsone.dev  -> memport:7417
```

- memport is its own compose project in `~deploy/memport`
  (`deploy/compose.yml`) and publishes **no ports**. It joins
  Documint's network as an external network, so Documint's Caddy
  reaches it as `memport:7417`.
- Image: `deploy/Dockerfile`, a static binary on `scratch`, about
  18 MB. It runs as uid 65532 with a read-only root filesystem, no
  capabilities, no-new-privileges, 256 MB memory cap.
  `deploy/build-image.sh` builds it locally. It ships with `docker
  save | ssh docker load` (no registry, no source code on the server).
- Secrets: `~deploy/memport/web.env` (mode 600), from
  `deploy/web.env.example`.
- Proxy: `deploy/memport.caddy`, a site block for Documint's Caddy.

## The Caddy catch, and the fix

Adding memport's site block straight into `/opt/documint/Caddyfile`
works until the next Documint deploy overwrites that file. Caddy
only rereads it on restart, so memport would keep working after a
deploy, then silently vanish the next time the Caddy container
restarts (reboot, Docker update).

**Durable fix: a one-time change in the Documint repo** (it ships
through Documint's normal CI deploy):

1. `Caddyfile`: add at the very top, outside the site block:
   `import /etc/caddy/sites/*.caddy`
   (a glob with no matches is fine; Caddy just logs a warning).
2. `docker-compose.yml`, `caddy.volumes`: add
   `- ${CADDY_SITES:-./caddy-sites}:/etc/caddy/sites:ro`
3. `scripts/deploy.sh`, next to the `CADDYFILE` export:
   `mkdir -p "$ROOT/caddy-sites"` and `export CADDY_SITES="$ROOT/caddy-sites"`.

After that deploy, any file in `/opt/documint/caddy-sites/` is
served, and Documint deploys never touch it. That deploy recreates
the Caddy container once (new mount), a few seconds' blip for
documint.botsone.dev. Later memport changes only need a graceful
`caddy reload` (no downtime).

Interim option if memport has to go up before that: put the block in
`/opt/documint/Caddyfile` and reload, knowing it lasts only until a
Documint deploy plus a Caddy restart.

## Open decision: which memory lives on the server

The volume starts empty. Options:

- **Fresh, server-only memory.** Simplest. Laptop agents keep using
  `~/.memport`; the server is a separate memory.
- **Copy of the laptop memory**, from the hourly git backup, loaded
  into the volume once or on a timer. If you edit it in the web UI on
  the server, those edits conflict with the laptop's next sync, so
  either treat the server copy as read-mostly or decide which side
  wins.
- **Server as the one main memory.** Laptop agents would have to
  reach the server's memory (MCP over SSH, or a future HTTP MCP
  transport). Not supported out of the box today.

The Obsidian vault (`MEMPORT_WIKI_PATH`) is a laptop path. On the
server the wiki tier is `/data/wiki` inside the volume.

There's no Ollama on the server, so it uses the hash-fallback
embedder. Chunks copied from the laptop (embedded with
`ollama:nomic-embed-text`) show as stale there.

## Steps

Each numbered step is a separate go-ahead.

### 1. DNS (owner, at the DNS provider)

`A memport.botsone.dev -> 135.181.204.214`. Check with
`getent hosts memport.botsone.dev`.

### 2. Documint repo change (see "The Caddy catch")

Commit to the Documint repo and let its CI deploy it. Then check that
documint.botsone.dev still works and `/opt/documint/caddy-sites` exists.

### 3. Secrets (laptop)

```bash
read -rs PW && printf '%s\n' "$PW" | go run ./cmd/memport-web hash-password; unset PW
openssl rand -base64 32        # session key
```

Fill a `web.env` from `deploy/web.env.example`. Keep the single
quotes: Compose then reads the `$` signs literally.

### 4. Build and ship the image (laptop -> server)

```bash
deploy/build-image.sh                       # -> memport-web:<git sha>
TAG=$(git rev-parse --short HEAD)
SSH="ssh -i ~/.ssh/id_documint_deploy deploy@135.181.204.214"
docker save memport-web:$TAG | gzip | $SSH 'gunzip | docker load'
```

### 5. Install and start (server, as `deploy`)

`/opt` is root-owned and `deploy` has no sudo, so memport lives in
`~deploy/memport`:

```bash
$SSH 'mkdir -p ~/memport && chmod 700 ~/memport'
scp -i ~/.ssh/id_documint_deploy deploy/compose.yml web.env deploy@135.181.204.214:memport/
$SSH "chmod 600 ~/memport/web.env && cd ~/memport && MEMPORT_TAG=$TAG docker compose up -d"
$SSH 'docker logs --tail 3 memport'     # "... (password login)"
```

### 6. Route it (server)

```bash
scp -i ~/.ssh/id_documint_deploy deploy/memport.caddy deploy@135.181.204.214:/opt/documint/caddy-sites/memport.caddy
$SSH 'docker exec documint-caddy-1 caddy validate --config /etc/caddy/Caddyfile && docker exec documint-caddy-1 caddy reload --config /etc/caddy/Caddyfile'
```

`validate` runs first, so a broken block never reaches the live
proxy, and `reload` is graceful: documint.botsone.dev stays up.

### 7. Verify (from outside)

```bash
curl -sI https://memport.botsone.dev/              # 200, landing page
curl -s  https://memport.botsone.dev/api/stats     # 401 {"error":"login required"}
curl -sI https://memport.botsone.dev/app           # 303 -> /login
curl -sI https://documint.botsone.dev/             # Documint unaffected
```

Then log in through a browser.

## Operating it

- **Update:** step 4 with the new tag, then
  `cd ~/memport && MEMPORT_TAG=<tag> docker compose up -d`.
  Delete old `memport-web:*` tags now and then; disk is tight.
- **Change the password:** new hash in `~/memport/web.env`, then
  `docker compose up -d --force-recreate`. Existing sessions stop
  working, since they're tied to the old hash.
- **Logs:** `docker logs -f memport`.
- **Back up** the `memport_data` volume if the server copy is the
  master.
- **Hosted (multi-account) mode:** see [hosted.md](hosted.md) for the
  switch, accounts, tokens and backups.
- **Remove:** delete `/opt/documint/caddy-sites/memport.caddy`, reload
  Caddy, then `docker compose down` in `~/memport` (add `-v` to delete
  the data too).
