# memport.botsone.dev as a multi-tenant service: plan

Status: plan for review. Nothing built, nothing deployed.

Decisions so far:
- **Sign-up**: waitlist. Anyone can ask; you approve each person.
- **Quota**: 200 MB per tenant.
- **Your data**: becomes your own tenant, isolated like everyone else's.
- **Earlier open issues**: all four picked, so the order below is a
  suggestion.

"Public" here means anyone can ask for an account. Nobody's memory is
ever public: the landing page is public, and everything else needs a
login or an API token for one tenant.

## 0. Fix first: wiki path traversal (exists today)

`GET /api/wiki/pages/{category}/{slug}` and `POST /api/wiki/confirm`
build file paths from user input. `/api/wiki/pages/entities/..%2F..%2F..%2Fx`
reads any `.md` file the process can see (I confirmed it with a test),
and confirm can rewrite one.

- **Today**: behind your login, and the container only sees `/data`, so
  the risk is small.
- **Multi-tenant**: this would be a direct cross-tenant read and write.

**Fix:**
- Category must be one of the four wiki categories.
- Slug must match `^[a-z0-9][a-z0-9-]*$`.
- `wiki.Store` also checks that every resolved path stays inside its
  own directory.
- Tests cover encoded `..`, `%2F`, absolute paths and symlinks.

Small. Ships on its own.

## 1. Scrub existing data

Add `memport scrub [--dry-run]`. It runs the new secret scrubber over
every stored chunk, fact and wiki page, rewrites what matches and
re-embeds the changed chunks. Run it on:
- the laptop's `~/.memport` (dry run first, then you decide);
- the server copy.

This has to happen before your data becomes a tenant.

## 2. Multi-tenant core

**Storage layout.** One full memport root per tenant:

```
/data/accounts.db                  accounts, sessions, tokens, waitlist, quotas
/data/tenants/<tenant-id>/         facts.db, vectors.db, wiki/  (a normal memport root)
```

`tenant-id` is 128 random bits and never comes from user input. A
tenant's data is a plain memport root, so export and "take my memory
home" stay trivial.

**Isolation is enforced by structure, not by remembering to check.**
- `Handler.Mem` (one global memory) goes away. An auth middleware
  resolves session or token → tenant, opens that tenant's
  `PortableMemory` from a small pool (LRU, about 32 open), and puts it
  on the request context. Handlers can only get memory from the
  context, so an endpoint that forgets to check simply won't compile.
- A route-table test enumerates every registered `/api/*` and `/mcp`
  route and asserts each one sits behind tenant auth.
- Cross-tenant tests run every endpoint as tenant A against tenant B's
  ids: memory ids, fact keys, wiki slugs, sources. Each must be 404,
  never another tenant's data.
- Ids are only looked up inside the tenant's own database, so memory
  `#42` in A and `#42` in B are unrelated.
- `MEMPORT_WIKI_PATH` and `--root` are ignored in hosted mode. The
  `root` field in stats and export is hidden (it leaks server paths).

**Accounts and login.**
- Email and password. PBKDF2-SHA256 at 600k iterations, which we
  already have; passwords of at least 12 characters, checked against a
  small bundled list of common ones.
- Sessions move from today's stateless signed cookie to a sessions
  table, so they can be revoked: "log out everywhere", and admin can
  kill a session. The cookie stays HttpOnly, Secure and SameSite=Lax,
  and the same-origin check on writes stays.
- Rate limits:
  - login: per IP (as now) **and** per account;
  - waitlist form: per IP, plus a cap on pending entries and a
    honeypot field;
  - token use: per token.
- Errors never reveal whether an email exists. Login, waitlist and
  reset all give the same answer.
- Admin is only you, by account flag. Admin can see the waitlist and
  each tenant's size, **not** other tenants' memories.

**Waitlist flow.** A public form takes an email and an optional note.
You approve it on an admin page, which gives you a one-time invite
link (valid 7 days) that you send yourself. The person sets their
password from that link. Password resets work the same way: you
generate a link.

**Quota.** 200 MB per tenant (the tenant directory's size, cached and
refreshed on write).
- Over quota, writes get a clear error and hooks skip quietly; reads,
  export, forget and delete keep working.
- The dashboard shows usage.
- The box has about 13 GB free, so that's room for roughly 50 full
  tenants. Worth watching.

**Account deletion.** "Delete my account" (with password re-entry)
removes the tenant directory and the account. Export first is offered.

**Your data.** It moves from `/data` to `/data/tenants/<your-id>/`
after the scrub, and your account is the admin. Your current
single-password login is replaced by your account.

## 3. API tokens and remote agents (item 3)

Tenants need agents that write to the server; local hooks only write
to a local folder.

- **Tokens are per tenant and named**, like "laptop claude-code".
  - Shown once; stored as SHA-256 of 32 random bytes; revocable.
  - The token list shows when each was last used.
  - Scope: `capture` (capture and recall only) or `full`.
- **Remote mode for the CLI and hooks**:
  `memport hooks install claude-code --remote https://memport.botsone.dev --token-file ~/.config/memport/token`.
  The hook commands then call the server instead of a local folder.
  The token file is mode 600; the token never goes on a command line
  or in `settings.json`.
- **MCP over HTTPS** at `/mcp` (streamable HTTP), with the token as a
  Bearer header, for agents that support remote MCP servers.
- Secret scrubbing runs on the server too, so it covers clients that
  skip it.

## 4. Fact extraction (later)

Turning captured turns into structured facts needs a model. The
server has no Ollama, and running it there would compete with Documint
for RAM. Options:
- extract on the client before upload, where Ollama runs;
- a small model on the server, if the box can take it.

Worth its own plan once 2 and 3 are in.

## Suggested order

1. **Step 0:** traversal fix. Now; small; also protects today's site.
2. **Step 1:** scrub. Run it on your data and you review the dry run.
3. **Step 2 and step 3 together** on a branch, with the isolation
   suite. Deploy with your yes: migrate your data, then open the
   waitlist.
4. **Step 4** after.

## Before opening it to anyone

- **Backups.** The `memport_data` volume has no backups today. With
  other people's data on it, it needs nightly snapshots (SQLite
  `.backup`, kept off-box), with a restore tested once.
- **A privacy page**: what's stored, that secrets are scrubbed but
  it's best-effort, who can see what (only you, plus admin metadata),
  how to export and delete, and no analytics.
- **Logs** must not contain memory text or tokens.

## Open question

- **Email**: the plan avoids sending email: you send invite and reset
  links yourself. A mail provider can come later if the waitlist grows.
