# Hosted mode: memport for several people on one server

`memport-web --hosted` serves many accounts from one server. Each
account gets its own memory (its own `vectors.db` and
wiki in `<data>/tenants/<random id>/`). Sign-ups are closed by default:
an admin adds accounts (`admin add-user`). With `MEMPORT_SIGNUPS=open`
the landing page shows a waitlist form that an admin approves. What visitors are told about their data is in
[`/privacy.html`](../internal/webapi/static/privacy.html); keep it
true when changing anything below.

## What's isolated, and how it's checked

- A request's account comes only from its session cookie or API
  token, never from anything in the URL or body. Every memory endpoint
  goes through one route table and one resolver
  (`internal/webapi/webapi.go`, `hosted.go`).
- `internal/webapi/hosted_test.go` and `hosted_tokens_test.go` run
  every endpoint as one account against another's ids, slugs, sources
  and searches. Breaking the resolver or the token scope check makes
  them fail.
- Admins see emails, dates and storage per account, not memory.
- The server's operator can still read the files. Nothing is
  encrypted per account; the privacy page says so.

## Accounts

| | |
|---|---|
| Create (admin) | `memport-web admin add-user --data DIR --base-url URL --email E [--admin] [--import-root OLD_ROOT]` prints a one-time set-password link (7 days). Send it yourself; nothing is emailed. |
| Waitlist | Only with `MEMPORT_SIGNUPS=open`. Requests from the landing page appear on the app's Admin page; Approve gives the same kind of link. |
| Lost password | `admin reset-link --email E`, or "new password link" on the Admin page. |
| List | `admin users --data DIR` |
| Delete | The user does it on their Account page (asks for their password). |

Logins: email + password (12+ characters), sessions stored server-side
(revocable, "log out everywhere"), failed logins limited per IP and per
account. Quota: `--quota-mb` (default 500). Past it, saving is refused;
reading, export, forget and delete keep working. A search holds the text
of every memory in the account it searches, about half the account's
size at its peak (235 MB for a 432 MB account), so raise the container's
`mem_limit` along with the quota.

## Agents on other machines (API tokens)

On the Account page, create a token:

- **capture**: can only save turns and fetch context for a prompt
  (`POST /api/hook/capture`, `POST /api/hook/recall`). Use it for hooks.
- **full**: every memory endpoint, as if logged in. Never account or
  admin endpoints.

Then, on the agent's machine:

```bash
mkdir -p ~/.config/memport && umask 077 && cat > ~/.config/memport/token   # paste, Ctrl-D
memport hooks install claude-code --remote https://memport.example.com --token-file ~/.config/memport/token
```

The installer refuses plain http (except localhost) and a token file
others can read, and tests the connection. Only the file's path goes
into `settings.json`. Hooks scrub secrets before sending. For Hermes,
install the plugin as usual and put `MEMPORT_REMOTE` and
`MEMPORT_TOKEN_FILE` in `~/.hermes/.env`.

The MCP server takes the same flags or env, with a **full** token
(it saves, recalls, forgets and reads stats):

```bash
memport-mcp --remote https://memport.example.com --token-file ~/.config/memport/token
```

### Moving a laptop's memory to the server

With a **full** token:

```bash
memport push --remote https://memport.example.com --token-file ~/.config/memport/token --dry-run
memport push --remote https://memport.example.com --token-file ~/.config/memport/token
```

Each memory keeps its source and date. The server skips text it
already has, so pushing again only sends what's new. The wiki tier
isn't pushed: it's plain markdown, copy its folder if you want it.

### Checking the wiring

`memport doctor` reads the Claude Code hooks and MCP entry and Hermes's
plugin and MCP entry, and says which store each uses (failing if they
differ), whether each runs the current build, whether each server
answers, its embedder, stale embeddings, queued captures, token file
permissions and token scope. Hooks and the Hermes plugin only need a
**capture** token; the MCP server needs a **full** one.

While the server can't be reached, remote captures wait in
`~/.local/state/memport/spool/` (scrubbed, mode 600) and go with the
next capture that gets through. Remote recall also searches the wiki
on the machine (`MEMPORT_WIKI_PATH`), so notes stay local.

## Embeddings on the server

`deploy/compose.hosted.yml` runs Ollama next to memport (no published
port; only memport reaches it). Pull the model once, then re-embed
what was saved with the keyword fallback:

```bash
docker exec memport-ollama ollama pull nomic-embed-text
docker restart memport     # memport picks the embedder when it opens a memory
```

then **Re-embed now** on the Dashboard (or `POST /api/reembed`). Saves
also catch up a few old memories each time. If Ollama is down when a
memory is opened, that memory uses the keyword fallback until it's
closed for being idle and opened again.

## Backups

```bash
memport-web admin backup --data DIR --out BACKUP_DIR --keep 7
```

takes a consistent snapshot while the server runs (SQLite
`VACUUM INTO` for every database, plus wikis), named
`memport-<UTC time>`, and keeps the newest 7. A snapshot has the data
directory's layout, so **restoring is copying a snapshot folder back
as the data directory** (with the server stopped).

On the memport.botsone.dev box, as `deploy`, nightly:

```
17 3 * * * docker exec memport /memport-web admin backup --data /hosted --out /backup --keep 7 >> ~/memport/backup.log 2>&1
```

Snapshots on the same disk don't survive losing the server. The
off-server, encrypted copy of `/backup` is not set up yet; it needs a
destination chosen by the owner (another machine of theirs over SSH,
a Hetzner Storage Box, or an S3-compatible bucket), then a tool that
encrypts before upload (restic is the plan).

## Switching memport.botsone.dev to hosted mode

Today the site runs single-user (`deploy/compose.yml`, one password,
memory in the `memport_data` volume). The switch, each step needing
the owner's go-ahead:

1. Build and ship the image (`deploy/build-image.sh`, `docker save |
   ssh ... docker load`), as for any update.
2. Copy `deploy/compose.hosted.yml` to `~/memport/compose.yml` on the
   server (keep the old one as `compose.single.yml`).
3. `MEMPORT_TAG=<tag> docker compose up -d`. The old memory stays in
   `memport_data`, mounted read-only at `/data`.
4. Create the owner's admin account from it:
   `docker exec memport /memport-web admin add-user --data /hosted --base-url https://memport.botsone.dev --email OWNER --admin --import-root /data`
   and open the printed link to set a password.
5. Check `https://memport.botsone.dev/app` shows the old memory.
6. Re-point local hooks: `memport hooks install claude-code --remote
   https://memport.botsone.dev --token-file ...` with a new token, if
   the agents should write to the server rather than the laptop.
7. Add the backup cron line above.

**Rollback:** put `compose.single.yml` back and `docker compose up -d`.
`memport_data` was only ever mounted read-only, so it's as it was.
