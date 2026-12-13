# memport: what's worth keeping

An inventory as of 2026-12-13, based on the real data on the laptop and the server, not on what the README says. Nothing has been changed, deleted or merged; this is for deciding.

## Verdict

memport's real value today is one thing: **Hermes saves what happens in a conversation and gets the relevant bits back next time, with secrets scrubbed before anything is stored.** All the real data comes from that path. Every chunk on the laptop was written by Hermes or by hand, during two days (Dec 11–12).

Most of the rest is either unused, not working as described, or built for users that don't exist yet:

- **The fact tier holds nothing.** The laptop has 0 facts.
- **The "semantic" search is keyword matching.** Ollama isn't installed, so 134 of 135 chunks use the bag-of-words fallback.
- **The wiki tier has filled the Obsidian vault with 42 auto-filed pages, none reviewed.** Most are one page per prompt, with titles like `user-yes`, `user-go` and `user-ready`.
- **The hosted multi-account service has one account, yours.**

The project is lopsided: the parts that carry the value are small, and the parts that cost the most to maintain carry the least.

## Urgent: a fix I shipped got rolled back

The wiki stale-page fix (commit `e74a66c`) was pushed to the PR #7 branch after that PR was already merged, so it never reached `main`. Google sign-in and re-embed were built on `main`, so **deploying them on Dec 13 removed the fix from the live server.**

- Live (`3c3c6ca`) and `main` don't have it; only `feature/hooks-and-capture-safety` does.
- The comment reply I drafted says the fix is in. It isn't, right now.
- **The fix:** cherry-pick `e74a66c` onto `main` (via a PR), rebuild and deploy. This is a small change, but it needs your yes. Don't post that reply until it's live again.

## Part by part

The table summarizes; the notes after it give the evidence.

| Part | Used? | Cost to keep | Recommendation |
|---|---|---|---|
| Vector tier + recall | **Yes**, the only part that is | Low | **Keep**, fix embeddings |
| Redaction | Yes, on every write | Low | **Keep** |
| Hermes plugin | **Yes**, the only real writer | Low | **Keep** |
| CLI (`memport`) | Yes, by hand and by hooks | Low | **Keep** |
| MCP server | Configured in Hermes | Low (173 lines) | **Keep** |
| Fact tier + regex router | No: 0 facts | Medium | **Cut** or rebuild |
| Wiki tier (auto-filing) | Writes, but nobody reads | Medium, and it clutters your vault | **Fix or turn off** |
| Curator | Never ran (needs Ollama) | Medium | **Cut** unless Ollama gets installed |
| TUI | No evidence of use | Low (312 lines, no tests) | **Cut** |
| `legacy-python/` | No, replaced by Go | Low but confusing | **Cut** |
| Claude Code hooks | Not installed on this laptop | Medium | **Keep** if you'll use Claude Code with it, otherwise freeze |
| Web UI (single-user) | Yes, it's how you look at memories | Medium | **Keep** |
| Hosted multi-account | 1 account (you) | **High** | **Decide**: see below |
| Google sign-in | Works, used once | Low | Goes with hosted |
| API tokens / remote hooks | Built for hosted; no tokens in use | Medium | Goes with hosted |
| Backups (server cron + Pi) | Set up today; neither has run on schedule yet | Low | **Keep** while hosted runs |
| Landing page | Live; the Show HN / YC texts were drafted | Low | Keep if you're launching, otherwise park |
| Supabase | Already cut: the plan was deleted and nothing was built | None | Done |

### Notes

**Vector tier and recall.** This is the product. But with Ollama missing, it falls back to a hashed bag-of-words. Recall then matches shared words, not meaning: an unrelated prompt scored 0.28 in testing. The single highest-value fix in the project is giving the laptop a real embedding model, for example installing Ollama with `nomic-embed-text` and then running `memport reembed`. Without that, "semantic memory" is a description, not a fact.

**Fact tier and router.** A regex looks for "my X is Y" patterns. In real conversations with Hermes it never fired: 0 facts. Its value would come from an LLM extracting facts, which needs a model. Until then, it's code, tests, a database and a dashboard card for nothing. Cutting it simplifies the router to "save to vectors, optionally file to the wiki".

**Wiki tier.** The idea (durable notes in your own Obsidian vault) is good. The current behaviour isn't:
- It files a page per long-enough prompt, with no reviewer. Nothing has ever been confirmed.
- The stale-page fix only changes what recall shows; the pages still pile up in the vault.
- One auto-filed page's title includes part of an SSH command, so redaction isn't covering page titles. That's worth checking regardless of what you decide.

Options: turn auto-filing off and keep the wiki for things you or the agent save on purpose (my pick), or keep auto-filing but only with the curator running on a real model.

**Curator.** It's a reasonable design, but it needs an Ollama chat model, so it has never run. It goes with the decision on Ollama.

**TUI and `legacy-python/`.** No sign of either being used; the Python version was replaced by Go on Dec 10. They're dead weight in the README and the build.

**Claude Code hooks.** The capture-safety work (redaction, pause, scrub) is shared with Hermes and stays either way. The Claude Code hook installer itself is unused on this machine.

**Hosted mode is the big decision.** It's the most expensive part of the project:
- **Code:** about 2,000 lines of Go across accounts, tenants, hosted routes, tokens and Google sign-in, plus deployment, backups and the Pi.
- **Responsibility:** it holds other people's conversation memories. That means keeping a public service secure, answering for data loss, and honouring the privacy page's promises.
- **Users:** one, you. Your own server data is 0.6 MB.

The honest options:

1. **Keep it as your own remote store only.** Close sign-ups, so the waitlist stays closed and you're the only account. You keep the web UI anywhere, plus off-laptop backups. Ongoing cost is low.
2. **Launch it** (Show HN etc.) and accept the ongoing cost. This only makes sense if the core works first. Today a new user would get keyword search and a cluttered wiki.
3. **Cut it** and go back to single-user `memport-web` behind a password. This removes the most code, but you lose Google sign-in and multi-device access.

My recommendation is **1 now, and 2 only after the core is fixed**. Launching before embeddings work would show people the weakest version of the idea.

### Branches and PRs

- **Merged:** PRs #1–#8. PR #8 (Google sign-in) is merged.
- **Not on `main`:**
  - `e74a66c` on `feature/hooks-and-capture-safety`: the stale-page fix. See the urgent section above.
  - `feature/reembed` (`3c3c6ca`): live on the server, not pushed.
  - `fix/wiki-duplicate-heading` (`5fb66be`): one commit, in another session's worktree, unmerged.
- **Fully merged, safe to delete:** `feature/memport-web-landing`, `fix/curator-json-parsing-fragility`, `feature/curation-pass-and-configurable-threshold`, and on GitHub `feature/memport-web-phase1/2/3-design` and `docs/web-frontend-plan`.
- **Server images:** five are kept, and the oldest three can go.

## What I'd do, in order

1. Restore the stale-page fix: cherry-pick `e74a66c` to `main`, deploy.
2. Push `feature/reembed`, and land `fix/wiki-duplicate-heading`.
3. Get real embeddings on the laptop (install Ollama, then `memport reembed`).
4. Turn off wiki auto-filing. Decide whether to delete or keep the 42 auto-filed pages (your call: they're in your vault).
5. Cut the fact tier and regex router, the TUI, `legacy-python/` and, unless Ollama stays, the curator.
6. Close hosted sign-ups (option 1). Revisit launching once 3 and 4 are done.
7. Delete the merged branches and old images.
