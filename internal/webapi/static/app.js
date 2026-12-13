// memport-web frontend. No framework, no build step -- hand-written
// DOM and fetch(), same spirit as the rest of memport. The sidebar
// shell lives in app.html and is never re-rendered; each route only
// owns #app.
//
// Routes are hash-based and may carry a query string, so a search or
// filter survives a refresh and can be bookmarked:
//   #/recall?q=editor   #/facts?entity=self   #/wiki?filter=ci

const app = document.getElementById("app");
let wikiPagesCache = [];
let session = null; // from /api/session: {auth, hosted, email, admin}

const routes = {
  "#/": { title: "Dashboard", render: renderDashboard },
  "#/captured": { title: "Captured", render: renderCaptured },
  "#/recall": { title: "Recall", render: renderRecall },
  "#/remember": { title: "Remember", render: renderRemember },
  "#/facts": { title: "Facts", render: renderFacts },
  "#/wiki": { title: "Wiki", render: renderWikiList },
  "#/review": { title: "Review", render: renderReview },
  "#/account": { title: "Account", render: renderAccount },
  "#/admin": { title: "Admin", render: renderAdmin },
};

// ---------- helpers ----------

async function api(path, opts) {
  const res = await fetch(path, opts);
  if (res.status === 401) {
    // session expired (or never existed): back to the login page
    location.href = "/login?" + new URLSearchParams({ next: "/app" + location.hash });
    throw new Error("login required");
  }
  let body;
  try {
    body = await res.json();
  } catch (_) {
    throw new Error(`${res.status} ${res.statusText || "bad response"}`);
  }
  if (!res.ok) throw new Error(body.error || res.statusText);
  return body;
}

function postJSON(path, payload) {
  return api(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

function sendJSON(method, path, payload) {
  const opts = { method };
  if (payload !== undefined) {
    opts.headers = { "Content-Type": "application/json" };
    opts.body = JSON.stringify(payload);
  }
  return api(path, opts);
}

function setCapturePaused(paused) {
  return sendJSON("POST", "/api/capture", { paused });
}

function escapeHtml(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function confidencePill(c) {
  if (!c) return "";
  return `<span class="pill pill-${escapeHtml(c)}">${escapeHtml(c)}</span>`;
}

function loading(what) {
  return `<p class="loading muted">${escapeHtml(what)}</p>`;
}

function errorBox(e) {
  return `<p class="error" role="alert">${escapeHtml(e.message || e)}</p>`;
}

function emptyState(title, hint) {
  return `<div class="empty"><p class="empty-title">${title}</p>${hint ? `<p class="muted">${hint}</p>` : ""}</div>`;
}

function wikiHref(category, slug) {
  return `#/wiki/${encodeURIComponent(category)}/${encodeURIComponent(slug)}`;
}

// Excerpts come straight from the markdown body; show them as plain
// text rather than leaking ** and [[...]] into the list.
function plainExcerpt(md) {
  return String(md || "")
    .replace(/\[\[([^\]|]+)(?:\|([^\]]+))?\]\]/g, (_m, slug, label) => (label || slug).trim())
    .replace(/\*\*(.+?)\*\*/g, "$1")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/^\s*[-*#]+\s*/gm, "")
    .replace(/\s+/g, " ")
    .trim();
}

function relTime(unixSeconds) {
  if (!unixSeconds) return "";
  const s = Date.now() / 1000 - unixSeconds;
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

function parseHash() {
  const raw = location.hash || "#/";
  const qi = raw.indexOf("?");
  const path = qi === -1 ? raw : raw.slice(0, qi);
  const params = new URLSearchParams(qi === -1 ? "" : raw.slice(qi + 1));
  return { path, params };
}

// Update the query part of the hash without re-rendering the screen.
function setHashQuery(path, params) {
  const qs = new URLSearchParams(params).toString();
  history.replaceState(null, "", path + (qs ? "?" + qs : ""));
}

// ---------- shell ----------

async function showLogoutIfAuth() {
  try {
    const s = await api("/api/session");
    session = s;
    document.getElementById("logout-form").hidden = !s.auth;
    document.getElementById("nav-account").hidden = !s.hosted;
    document.getElementById("nav-admin").hidden = !s.admin;
  } catch (_) {
    // no session info: leave the logout button hidden
  }
}

async function refreshShell() {
  const footer = document.getElementById("sidebar-footer");
  try {
    const s = await api("/api/stats");
    footer.innerHTML = `
      <div class="embedder"><span class="status-dot ${s.embedder.startsWith("ollama") ? "ok" : ""}" aria-hidden="true"></span>${escapeHtml(s.embedder)}</div>
      ${s.root ? `<div title="memory root">${escapeHtml(s.root)}</div>` : ""}
      ${session && session.email ? `<div>${escapeHtml(session.email)}</div>` : ""}`;
  } catch (e) {
    footer.innerHTML = errorBox(e);
  }
  try {
    const pending = await api("/api/wiki/review");
    const badge = document.getElementById("review-count");
    badge.textContent = pending.length;
    badge.hidden = pending.length === 0;
  } catch (_) {
    // the review screen will show the error itself
  }
}

function setActiveNav(path) {
  const base = path.startsWith("#/wiki") ? "#/wiki" : path;
  document.querySelectorAll("#nav a[data-route]").forEach((a) => {
    const on = a.dataset.route === base;
    a.classList.toggle("active", on);
    if (on) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  });
}

function setNavOpen(open) {
  document.getElementById("sidebar").classList.toggle("open", open);
  document.getElementById("nav-toggle").setAttribute("aria-expanded", String(open));
  document.getElementById("nav-toggle").textContent = open ? "Close" : "Menu";
}

document.getElementById("nav-toggle").addEventListener("click", () => {
  setNavOpen(!document.getElementById("sidebar").classList.contains("open"));
});

// "/" jumps to search from anywhere (unless you're already typing).
document.addEventListener("keydown", (ev) => {
  if (ev.key === "Escape") setNavOpen(false);
  if (ev.key !== "/" || ev.metaKey || ev.ctrlKey || ev.altKey) return;
  const tag = (document.activeElement && document.activeElement.tagName) || "";
  if (["INPUT", "TEXTAREA", "SELECT"].includes(tag)) return;
  ev.preventDefault();
  const box = document.querySelector("[data-search]");
  if (box) box.focus();
  else location.hash = "#/recall";
});

// ---------- dashboard ----------

async function renderDashboard() {
  app.innerHTML = `
    <div class="page-head"><h1>Dashboard</h1></div>
    <form id="quick-recall" class="search-bar" role="search">
      <input name="q" type="search" placeholder="recall anything..." aria-label="Recall" data-search autocomplete="off" required>
      <button type="submit">Recall</button>
    </form>
    <div id="dash-body">${loading("loading stats...")}</div>`;
  document.getElementById("quick-recall").addEventListener("submit", (ev) => {
    ev.preventDefault();
    const q = new FormData(ev.target).get("q").trim();
    if (q) location.hash = "#/recall?" + new URLSearchParams({ q });
  });

  const body = document.getElementById("dash-body");
  try {
    const [s, pending] = await Promise.all([
      api("/api/stats"),
      api("/api/wiki/review").catch(() => null),
    ]);
    const entities = s.entities || [];
    const chips = entities.length
      ? entities.map((e) => `<a class="chip mono" href="#/facts?${new URLSearchParams({ entity: e })}">${escapeHtml(e)}</a>`).join("")
      : `<span class="muted">no entities yet</span>`;
    const fallback = !s.embedder.startsWith("ollama");
    const pendingCount = pending ? pending.length : null;

    body.innerHTML = `
      ${s.capture_paused ? `
        <div class="notice notice-warn" role="status">
          <strong>Automatic capture is paused.</strong>
          Agents' hooks and saves store nothing until you resume. Recall still works.
          <button type="button" class="secondary small" id="dash-resume">Resume capture</button>
        </div>` : ""}
      ${s.stale_model_chunks ? `
        <div class="notice notice-warn" role="status">
          <strong>${s.stale_model_chunks} stale chunk(s).</strong>
          They were embedded with a different model than <span class="mono">${escapeHtml(s.embedder)}</span>,
          so they recall poorly until re-embedded.
          <button type="button" class="secondary small" id="dash-reembed">Re-embed now</button>
        </div>` : ""}
      <div class="stat-grid">
        <a class="stat stat-link" href="#/facts">
          <div class="label">Facts</div>
          <div class="value">${s.facts}</div>
          <div class="sub">${entities.length} entit${entities.length === 1 ? "y" : "ies"}</div>
        </a>
        <a class="stat stat-link" href="#/captured">
          <div class="label">Memories</div>
          <div class="value">${s.vector_chunks}</div>
          <div class="sub">${(s.vector_sources || []).length} source${(s.vector_sources || []).length === 1 ? "" : "s"} / see what was captured &rarr;</div>
        </a>
        <a class="stat stat-link" href="#/wiki">
          <div class="label">Wiki pages</div>
          <div class="value">${s.wiki_pages}</div>
          <div class="sub">browse &rarr;</div>
        </a>
        <a class="stat stat-link ${pendingCount ? "stat-attn" : ""}" href="#/review">
          <div class="label">Waiting on review</div>
          <div class="value">${pendingCount ?? "-"}</div>
          <div class="sub">${pendingCount ? "auto-filed pages need a human" : "queue is clear"}</div>
        </a>
      </div>

      <section class="dash-section">
        <h2>Entities</h2>
        <div class="chips">${chips}</div>
      </section>

      <section class="dash-section">
        <h2>Embedder</h2>
        <p class="mono">${escapeHtml(s.embedder)}</p>
        ${fallback ? `<p class="muted">Using the zero-dependency fallback: recall matches shared words, not meaning.
          Run <code>ollama pull nomic-embed-text</code> with Ollama running for real semantic recall.</p>`
          : `<p class="muted">Local neural embeddings via Ollama.</p>`}
      </section>

      <section class="dash-section dash-foot">
        <p class="muted mono">root: ${escapeHtml(s.root)}</p>
        <a class="button-link secondary" href="/api/export" download>Export JSON</a>
      </section>`;
    const resume = document.getElementById("dash-resume");
    if (resume) resume.addEventListener("click", async () => {
      resume.disabled = true;
      try { await setCapturePaused(false); renderDashboard(); } catch (e) { resume.disabled = false; resume.title = e.message; }
    });
  } catch (e) {
    body.innerHTML = errorBox(e);
  }
}

// ---------- recall ----------

async function renderRecall(params) {
  const initial = params.get("q") || "";
  app.innerHTML = `
    <div class="page-head"><h1>Recall</h1></div>
    <form id="recall-form" class="search-bar" role="search">
      <input name="q" type="search" placeholder="what do you want to recall?" aria-label="Recall query" data-search autocomplete="off" required value="${escapeHtml(initial)}">
      <button type="submit">Search</button>
    </form>
    <div id="recall-results" aria-live="polite">${initial ? "" : emptyState("Ask in plain words.", "Same grammar as <code>memport recall</code>: facts, related memories and wiki pages come back together.")}</div>`;

  const form = document.getElementById("recall-form");
  async function run(q) {
    const out = document.getElementById("recall-results");
    out.innerHTML = loading("searching...");
    try {
      const r = await postJSON("/api/recall", { q });
      out.innerHTML = renderRecallResult(r, q);
    } catch (e) {
      out.innerHTML = errorBox(e);
    }
  }
  form.addEventListener("submit", (ev) => {
    ev.preventDefault();
    const q = new FormData(form).get("q").trim();
    if (!q) return;
    setHashQuery("#/recall", { q });
    run(q);
  });
  const input = form.querySelector("input");
  if (initial) run(initial);
  else input.focus();
}

function renderRecallResult(r, q) {
  const facts = (r.Facts || []).map((f) => `<li class="mono"><span class="muted">${escapeHtml(f.Entity)}.</span>${escapeHtml(f.Key)} = <strong>${escapeHtml(f.Value)}</strong></li>`).join("");
  const hits = (r.VectorHits || []).map((h) => `<li><span class="score mono">${h.Score.toFixed(2)}</span><span>${escapeHtml(h.Text)}</span></li>`).join("");
  const trust = (w) => w.Confirmed ? '<span class="chip mono">confirmed</span>'
    : w.Unreviewed ? `<span class="chip mono" title="filed automatically; nobody has reviewed it">unreviewed${w.AgeDays ? ", " + w.AgeDays + "d" : ""}</span>` : "";
  const wiki = (r.WikiMatches || []).map((w) => `<li><a href="${wikiHref(w.Category, w.Slug)}" class="mono">${escapeHtml(w.Category)}/${escapeHtml(w.Slug)}</a> ${trust(w)} <span class="muted">${escapeHtml(w.Line)}</span></li>`).join("");
  if (!facts && !hits && !wiki) {
    return emptyState(`Nothing found for "${escapeHtml(q)}".`, `Try other words, or <a href="#/remember">remember something</a> first.`);
  }
  return `
    ${facts ? `<div class="card"><h3>Known facts</h3><ul class="plain">${facts}</ul></div>` : ""}
    ${hits ? `<div class="card"><h3>Related memories</h3><ul class="plain hits">${hits}</ul></div>` : ""}
    ${wiki ? `<div class="card"><h3>Wiki pages</h3><ul class="plain">${wiki}</ul></div>` : ""}`;
}

// ---------- remember ----------

async function renderRemember() {
  app.innerHTML = `
    <div class="page-head"><h1>Remember</h1></div>
    <form id="remember-form" class="stack">
      <label for="remember-text">What should memport remember?</label>
      <textarea id="remember-text" name="text" rows="5" placeholder="my favorite editor is neovim" required></textarea>
      <div class="field-row">
        <input name="entity" placeholder="entity (defaults to self)" aria-label="Entity" autocomplete="off">
        <button type="submit">Remember</button>
      </div>
      <p class="hint muted">Ctrl/Cmd + Enter to submit. Short facts become structured; everything is embedded for recall.</p>
    </form>
    <div id="remember-result" aria-live="polite"></div>`;
  const form = document.getElementById("remember-form");
  const textarea = form.querySelector("textarea");
  textarea.focus();
  textarea.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) form.requestSubmit();
  });
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(form);
    const out = document.getElementById("remember-result");
    const btn = form.querySelector("button");
    btn.disabled = true;
    out.innerHTML = loading("storing...");
    try {
      const r = await postJSON("/api/remember", { text: data.get("text"), entity: data.get("entity") });
      const facts = r.facts_written || [];
      out.innerHTML = `<div class="card result">
        <h3>Stored</h3>
        <dl class="kv">
          <dt>facts written</dt><dd class="mono">${facts.length ? facts.map(escapeHtml).join("<br>") : '<span class="muted">none</span>'}</dd>
          <dt>vector chunks</dt><dd class="mono">${r.vector_chunks}</dd>
          ${(r.redacted || []).length ? `<dt>scrubbed</dt><dd>${r.redacted.map((k) => `<span class="chip mono">${escapeHtml(k)}</span>`).join(" ")} <span class="muted">removed before storing</span></dd>` : ""}
          ${r.wiki_suggested ? `<dt>wiki</dt><dd>${confidencePill("low")} suggested: ${escapeHtml(r.wiki_title_hint || "(untitled)")} <a href="#/review">review &rarr;</a></dd>` : ""}
        </dl>
      </div>`;
      form.reset();
      textarea.focus();
      refreshShell();
    } catch (e) {
      out.innerHTML = errorBox(e);
    } finally {
      btn.disabled = false;
    }
  });
}

// ---------- facts ----------

async function renderFacts(params) {
  const initialEntity = params.get("entity") || "";
  app.innerHTML = `
    <div class="page-head"><h1>Facts</h1><span class="muted mono" id="facts-count"></span></div>
    <form id="facts-filter" class="search-bar" role="search">
      <input name="entity" placeholder="filter by entity" aria-label="Filter by entity" value="${escapeHtml(initialEntity)}" data-search autocomplete="off">
      <button type="submit" class="secondary">Filter</button>
    </form>
    <details class="card add-fact">
      <summary>Set a fact</summary>
      <form id="facts-add">
        <div class="field-row">
          <input name="entity" placeholder="entity" aria-label="Entity" required value="${escapeHtml(initialEntity)}">
          <input name="key" placeholder="key" aria-label="Key" required>
          <input name="value" placeholder="value" aria-label="Value" required>
          <button type="submit">Set</button>
        </div>
        <p class="hint muted">Same path as <code>memport fact set</code>. Setting an existing key overwrites it.</p>
      </form>
    </details>
    <div id="facts-table" aria-live="polite">${loading("loading...")}</div>`;

  async function load(entity) {
    const table = document.getElementById("facts-table");
    const count = document.getElementById("facts-count");
    try {
      const path = "/api/facts" + (entity ? "?entity=" + encodeURIComponent(entity) : "");
      const facts = await api(path);
      count.textContent = facts.length ? `${facts.length} fact${facts.length === 1 ? "" : "s"}` : "";
      if (!facts.length) {
        table.innerHTML = entity
          ? emptyState(`No facts for <span class="mono">${escapeHtml(entity)}</span>.`, `<a href="#/facts">Show all facts</a>`)
          : emptyState("No facts yet.", `Set one above, or <a href="#/remember">remember</a> something like "my timezone is MST".`);
        return;
      }
      const rows = facts.map((f) => `<tr>
        <td><a href="#/facts?${new URLSearchParams({ entity: f.Entity })}">${escapeHtml(f.Entity)}</a></td>
        <td>${escapeHtml(f.Key)}</td>
        <td class="value-cell">${escapeHtml(f.Value)}</td>
        <td class="muted">${escapeHtml(f.Source)}</td>
        <td class="muted nowrap" title="${escapeHtml(f.Updated)}">${escapeHtml(relTime(Date.parse(f.Updated) / 1000))}</td>
        <td><button type="button" class="link-btn" data-del-entity="${escapeHtml(f.Entity)}" data-del-key="${escapeHtml(f.Key)}" aria-label="Delete ${escapeHtml(f.Entity)}.${escapeHtml(f.Key)}">delete</button></td>
      </tr>`).join("");
      table.innerHTML = `<div class="table-wrap"><table>
        <thead><tr><th>entity</th><th>key</th><th>value</th><th>source</th><th>updated</th><th><span class="sr-only">actions</span></th></tr></thead>
        <tbody>${rows}</tbody></table></div>`;
      table.querySelectorAll("[data-del-key]").forEach((btn) => btn.addEventListener("click", async () => {
        const { delEntity, delKey } = btn.dataset;
        if (!confirm(`Delete ${delEntity}.${delKey}? This can't be undone.`)) return;
        btn.disabled = true;
        try {
          await sendJSON("DELETE", `/api/facts/${encodeURIComponent(delEntity)}/${encodeURIComponent(delKey)}`);
          load(entity);
          refreshShell();
        } catch (e) {
          btn.disabled = false;
          btn.title = e.message;
          btn.textContent = "retry";
        }
      }));
    } catch (e) {
      table.innerHTML = errorBox(e);
    }
  }

  document.getElementById("facts-filter").addEventListener("submit", (ev) => {
    ev.preventDefault();
    const entity = new FormData(ev.target).get("entity").trim();
    setHashQuery("#/facts", entity ? { entity } : {});
    load(entity);
  });
  document.getElementById("facts-add").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(ev.target);
    try {
      await postJSON("/api/facts", { entity: data.get("entity"), key: data.get("key"), value: data.get("value") });
      ev.target.querySelector('[name="key"]').value = "";
      ev.target.querySelector('[name="value"]').value = "";
      ev.target.querySelector('[name="key"]').focus();
      load(new FormData(document.getElementById("facts-filter")).get("entity").trim());
      refreshShell();
    } catch (e) {
      document.getElementById("facts-table").innerHTML = errorBox(e);
    }
  });

  load(initialEntity);
}

// ---------- captured ----------

async function renderCaptured(params) {
  const source = params.get("source") || "";
  app.innerHTML = `
    <div class="page-head"><h1>Captured</h1><span class="muted mono" id="cap-count"></span></div>
    <div class="card capture-bar" id="capture-bar">${loading("checking capture...")}</div>
    <form id="cap-filter" class="search-bar" role="search">
      <input name="source" placeholder="filter by source, e.g. hook: or hermes:" aria-label="Filter by source" value="${escapeHtml(source)}" data-search autocomplete="off">
      <button type="submit" class="secondary">Filter</button>
    </form>
    <div id="cap-list" aria-live="polite">${loading("loading...")}</div>`;

  async function loadBar() {
    const bar = document.getElementById("capture-bar");
    try {
      const s = await api("/api/stats");
      bar.innerHTML = s.capture_paused
        ? `<div><strong>Automatic capture is paused.</strong>
             <p class="muted">Agent hooks and agents' own saves store nothing. Recall and storing by hand still work.</p></div>
           <button type="button" id="cap-toggle">Resume capture</button>`
        : `<div><strong>Automatic capture is on.</strong>
             <p class="muted">Agents save as you work. Secrets (keys, tokens, passwords) are scrubbed before anything is stored.</p></div>
           <button type="button" class="secondary" id="cap-toggle">Pause capture</button>`;
      const btn = document.getElementById("cap-toggle");
      btn.addEventListener("click", async () => {
        btn.disabled = true;
        try { await setCapturePaused(!s.capture_paused); loadBar(); } catch (e) { btn.disabled = false; btn.title = e.message; }
      });
    } catch (e) {
      bar.innerHTML = errorBox(e);
    }
  }

  async function load(prefix) {
    const list = document.getElementById("cap-list");
    const count = document.getElementById("cap-count");
    try {
      const items = await api("/api/memories?" + new URLSearchParams({ limit: 100, source: prefix }));
      count.textContent = items.length ? `newest ${items.length}` : "";
      if (!items.length) {
        list.innerHTML = prefix
          ? emptyState(`Nothing from <span class="mono">${escapeHtml(prefix)}</span>.`, `<a href="#/captured">Show everything</a>`)
          : emptyState("Nothing captured yet.", "Wire an agent in (<code>memport hooks install claude-code</code>, or the MCP server) and it fills itself in.");
        return;
      }
      list.innerHTML = items.map((m) => `
        <article class="card mem-item" data-id="${m.ID}">
          <div class="mem-meta mono">
            <span title="${escapeHtml(m.Created)}">${escapeHtml(relTime(Date.parse(m.Created) / 1000))}</span>
            <a href="#/captured?${new URLSearchParams({ source: m.Source })}" title="Show only this source">${escapeHtml(m.Source)}</a>
            <span class="muted">#${m.ID}</span>
          </div>
          <p class="mem-text">${escapeHtml(m.Text)}</p>
          <div class="mem-actions">
            <button type="button" class="link-btn" data-forget="${m.ID}">forget</button>
            <button type="button" class="link-btn" data-forget-source="${escapeHtml(m.Source)}">forget all from this source</button>
          </div>
        </article>`).join("");
      list.querySelectorAll("[data-forget]").forEach((btn) => btn.addEventListener("click", async () => {
        btn.disabled = true;
        try {
          await sendJSON("DELETE", "/api/memories/" + btn.dataset.forget);
          btn.closest(".mem-item").remove();
          refreshShell();
        } catch (e) {
          btn.disabled = false;
          btn.title = e.message;
          btn.textContent = "retry forget";
        }
      }));
      list.querySelectorAll("[data-forget-source]").forEach((btn) => btn.addEventListener("click", async () => {
        const src = btn.dataset.forgetSource;
        if (!confirm(`Forget every memory from ${src}? This can't be undone.`)) return;
        btn.disabled = true;
        try {
          await sendJSON("DELETE", "/api/memories?" + new URLSearchParams({ source: src }));
          load(prefix);
          refreshShell();
        } catch (e) {
          btn.disabled = false;
          btn.title = e.message;
        }
      }));
    } catch (e) {
      list.innerHTML = errorBox(e);
    }
  }

  document.getElementById("cap-filter").addEventListener("submit", (ev) => {
    ev.preventDefault();
    const prefix = new FormData(ev.target).get("source").trim();
    setHashQuery("#/captured", prefix ? { source: prefix } : {});
    load(prefix);
  });
  loadBar();
  load(source);
}

// ---------- wiki ----------

async function renderWikiList(params) {
  app.innerHTML = `<div class="page-head"><h1>Wiki</h1></div>${loading("loading...")}`;
  try {
    const pages = await api("/api/wiki/pages");
    wikiPagesCache = pages;
    if (!pages.length) {
      app.innerHTML = `<div class="page-head"><h1>Wiki</h1></div>` +
        emptyState("No wiki pages yet.", "Long notes you remember are auto-filed here for review. Agents can also curate the markdown directly.");
      return;
    }
    const initial = params.get("filter") || "";
    app.innerHTML = `
      <div class="page-head"><h1>Wiki</h1><span class="muted mono">${pages.length} page${pages.length === 1 ? "" : "s"}</span></div>
      <form class="search-bar" role="search" id="wiki-filter-form">
        <input name="filter" type="search" placeholder="filter pages by title, slug or tag" aria-label="Filter wiki pages" data-search autocomplete="off" value="${escapeHtml(initial)}">
      </form>
      <div id="wiki-sections"></div>`;

    const input = document.querySelector("#wiki-filter-form input");
    function draw() {
      const f = input.value.trim().toLowerCase();
      const match = (p) => !f || [p.title, p.slug, p.category, ...(p.tags || [])].some((v) => (v || "").toLowerCase().includes(f));
      const byCategory = {};
      for (const p of pages.filter(match)) (byCategory[p.category] = byCategory[p.category] || []).push(p);
      const cats = Object.keys(byCategory).sort();
      document.getElementById("wiki-sections").innerHTML = cats.length
        ? cats.map((cat) => `
          <section class="wiki-cat">
            <h2 class="cat-head mono">${escapeHtml(cat)} <span class="muted">${byCategory[cat].length}</span></h2>
            <ul class="page-list">${byCategory[cat].map((p) => `
              <li>
                <a href="${wikiHref(p.category, p.slug)}" class="page-link">
                  <span class="page-title">${escapeHtml(p.title || p.slug)} ${confidencePill(p.confidence)}</span>
                  ${p.excerpt ? `<span class="page-excerpt">${escapeHtml(plainExcerpt(p.excerpt))}</span>` : ""}
                  <span class="page-meta mono">${escapeHtml(p.slug)}${p.updated ? " / " + escapeHtml(p.updated) : ""}${(p.tags || []).length ? " / " + p.tags.map(escapeHtml).join(", ") : ""}</span>
                </a>
              </li>`).join("")}
            </ul>
          </section>`).join("")
        : emptyState(`No pages match "${escapeHtml(input.value)}".`);
    }
    input.addEventListener("input", () => {
      const f = input.value.trim();
      setHashQuery("#/wiki", f ? { filter: f } : {});
      draw();
    });
    document.getElementById("wiki-filter-form").addEventListener("submit", (ev) => ev.preventDefault());
    draw();
  } catch (e) {
    app.innerHTML = `<div class="page-head"><h1>Wiki</h1></div>${errorBox(e)}`;
  }
}

// Minimal markdown: headers, bold, lists, [[wikilinks]] resolved
// against wikiPagesCache, paragraphs. Not a full renderer --
// memport's wiki pages are plain, mechanically-generated markdown,
// not arbitrary documents, so this covers what actually shows up.
function renderMarkdownBody(raw, linkIndex) {
  let text = escapeHtml(raw || "");
  text = text.replace(/^### (.*)$/gm, "<h3>$1</h3>");
  text = text.replace(/^## (.*)$/gm, "<h2>$1</h2>");
  text = text.replace(/^# (.*)$/gm, "<h1>$1</h1>");
  text = text.replace(/\*\*(.+?)\*\*/g, "<strong>$1</strong>");
  text = text.replace(/`([^`\n]+)`/g, "<code>$1</code>");
  text = text.replace(/\[\[([^\]|]+)(?:\|([^\]]+))?\]\]/g, (_m, slug, label) => {
    slug = slug.trim();
    const display = (label || slug).trim();
    const target = linkIndex[slug];
    if (target) return `<a href="${wikiHref(target.category, target.slug)}">${display}</a>`;
    return `<span class="dead-link" title="page not found in wiki index">[[${display}]]</span>`;
  });
  return text.split(/\n\n+/).map((block) => {
    block = block.trim();
    if (!block) return "";
    if (block.startsWith("<h")) return block;
    const lines = block.split("\n");
    if (lines.every((l) => /^\s*[-*] /.test(l))) {
      return `<ul>${lines.map((l) => `<li>${l.replace(/^\s*[-*] /, "")}</li>`).join("")}</ul>`;
    }
    return `<p>${block.replace(/\n/g, "<br>")}</p>`;
  }).join("\n");
}

// Pages are written as "# Title\n\nbody"; the title is already the
// screen's h1, so drop the duplicate heading from the rendered body.
function stripTitleHeading(body, title) {
  const m = String(body || "").match(/^\s*# (.*)\n+/);
  if (m && title && m[1].trim() === title.trim()) return body.slice(m[0].length);
  return body;
}

async function renderWikiDetail(category, slug) {
  app.innerHTML = loading("loading...");
  try {
    if (!wikiPagesCache.length) wikiPagesCache = await api("/api/wiki/pages");
    const linkIndex = {};
    for (const p of wikiPagesCache) linkIndex[p.slug] = { category: p.category, slug: p.slug };

    const page = await api(`/api/wiki/pages/${encodeURIComponent(category)}/${encodeURIComponent(slug)}`);
    document.title = `${page.title || slug} / memport`;
    const fields = page.fields || {};
    const meta = ["updated", "created", "sources"].filter((k) => fields[k])
      .map((k) => `<span class="chip mono">${escapeHtml(k)}: ${escapeHtml(fields[k])}</span>`).join("");
    const tags = (page.tags || []).map((t) => `<span class="chip mono">#${escapeHtml(t)}</span>`).join("");
    app.innerHTML = `
      <a href="#/wiki" class="back-link">&larr; wiki</a>
      <div class="page-head wrap-head"><h1>${escapeHtml(page.title || slug)}</h1>${confidencePill(page.confidence)}</div>
      <p class="muted mono crumbs">${escapeHtml(category)}/${escapeHtml(slug)}</p>
      ${meta || tags ? `<div class="chips">${meta}${tags}</div>` : ""}
      <article class="card page-body">${renderMarkdownBody(stripTitleHeading(page.body, page.title), linkIndex)}</article>
      <details><summary>raw markdown</summary><pre>${escapeHtml(page.body)}</pre></details>`;
  } catch (e) {
    app.innerHTML = `<a href="#/wiki" class="back-link">&larr; wiki</a>${errorBox(e)}`;
  }
}

// ---------- review ----------

async function renderReview() {
  app.innerHTML = `<div class="page-head"><h1>Review</h1></div>${loading("loading...")}`;
  await loadReview();
}

async function loadReview() {
  try {
    const pending = await api("/api/wiki/review");
    if (!pending.length) {
      app.innerHTML = `<div class="page-head"><h1>Review</h1></div>` +
        emptyState("Nothing waiting on review.", "Auto-filed wiki pages show up here until a human confirms them.");
      return;
    }
    const cards = pending.map((p) => `
      <div class="card review-card">
        <div class="review-main">
          <h3><a href="${wikiHref(p.Category, p.Slug)}">${escapeHtml(p.Title || p.Slug)}</a> ${confidencePill(p.Confidence)}</h3>
          <p class="muted mono">${escapeHtml(p.Category)}/${escapeHtml(p.Slug)} / ${p.AgeDays} day${p.AgeDays === 1 ? "" : "s"} old</p>
        </div>
        <button class="confirm-btn" data-category="${escapeHtml(p.Category)}" data-slug="${escapeHtml(p.Slug)}">Confirm</button>
      </div>`).join("");
    app.innerHTML = `
      <div class="page-head"><h1>Review</h1><span class="muted mono">${pending.length} pending</span></div>
      <p class="muted">Auto-filed pages waiting on a human. Confirm is the only way a page reaches ${confidencePill("high")}.</p>
      ${cards}`;
    document.querySelectorAll(".confirm-btn").forEach((btn) => {
      btn.addEventListener("click", async () => {
        btn.disabled = true;
        btn.textContent = "confirming...";
        try {
          await postJSON("/api/wiki/confirm", { category: btn.dataset.category, slug: btn.dataset.slug });
          await loadReview();
          refreshShell();
        } catch (e) {
          btn.disabled = false;
          btn.textContent = "Retry confirm";
          btn.title = e.message;
        }
      });
    });
  } catch (e) {
    app.innerHTML = `<div class="page-head"><h1>Review</h1></div>${errorBox(e)}`;
  }
}

// ---------- account (hosted mode) ----------

function formatMB(bytes) {
  return (bytes / (1 << 20)).toFixed(bytes < (10 << 20) ? 1 : 0) + " MB";
}

async function renderAccount() {
  app.innerHTML = `<div class="page-head"><h1>Account</h1></div>${loading("loading...")}`;
  let a;
  try {
    a = await api("/api/account");
  } catch (e) {
    app.innerHTML = `<div class="page-head"><h1>Account</h1></div>${errorBox(e)}`;
    return;
  }
  let pct = a.quota_bytes ? Math.min(100, Math.round((a.usage_bytes / a.quota_bytes) * 100)) : 0;
  if (a.usage_bytes > 0 && pct < 1) pct = 1; // a sliver, so non-empty never reads as zero
  app.innerHTML = `
    <div class="page-head"><h1>Account</h1><span class="muted mono">${escapeHtml(a.email)}</span></div>
    <section class="card">
      <h2>Storage</h2>
      <p class="mono">${formatMB(a.usage_bytes)} ${a.quota_bytes ? `of ${formatMB(a.quota_bytes)}` : "(no limit)"}</p>
      ${a.quota_bytes ? `<div class="usage-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${pct}"><span id="usage-fill"></span></div>` : ""}
      <p class="muted">Your memory is stored on this server, separate from every other account. Only you can read it; the admin sees your email and this number.
        <a href="/api/export" download>Export it</a> any time. <a href="/privacy.html">Privacy</a>.</p>
    </section>
    <section class="card">
      <h2>Change password</h2>
      <form id="pw-form" class="stack">
        <input type="email" value="${escapeHtml(a.email)}" autocomplete="username" hidden readonly>
        <label for="pw-current">Current password</label>
        <input type="password" id="pw-current" autocomplete="current-password" required>
        <label for="pw-new">New password</label>
        <input type="password" id="pw-new" autocomplete="new-password" minlength="12" required>
        <p class="hint muted">At least 12 characters. Changing it logs out your other devices.</p>
        <div><button type="submit">Change password</button></div>
        <p id="pw-result" role="status" hidden></p>
      </form>
    </section>
    <section class="card">
      <h2>Connect your agents</h2>
      <p class="muted">A token lets hooks or the CLI on your own machines save to and recall from this memory.
        A <strong>capture</strong> token can only save turns and fetch context for a prompt, which is all the hooks need;
        a <strong>full</strong> token can also list, search, export and delete. Revoke a token if a machine is lost.</p>
      <div id="tok-list">${loading("loading...")}</div>
      <form id="tok-form" class="field-row">
        <label class="sr-only" for="tok-name">Token name</label>
        <input id="tok-name" placeholder="name, e.g. work laptop" maxlength="80" required>
        <label class="sr-only" for="tok-scope">Scope</label>
        <select id="tok-scope"><option value="capture">capture</option><option value="full">full</option></select>
        <button type="submit">New token</button>
      </form>
      <div id="tok-new" aria-live="polite"></div>
    </section>
    <section class="card">
      <h2>Sessions</h2>
      <p class="muted">Lost a device, or logged in somewhere you shouldn't have?</p>
      <button type="button" class="secondary" id="logout-all">Log out everywhere</button>
    </section>
    <section class="card danger-zone">
      <h2>Delete account</h2>
      <details>
        <summary>Delete my account and everything in my memory</summary>
        <form id="delete-form" class="stack">
          <p>This removes your memory from this server for good: facts, memories and wiki. It can't be undone. <a href="/api/export" download>Export first</a> if you want a copy.</p>
          <label for="delete-pw">Password</label>
          <input type="password" id="delete-pw" autocomplete="current-password" required>
          <div><button type="submit" class="danger">Delete my account</button></div>
          <p class="error" id="delete-result" role="alert" hidden></p>
        </form>
      </details>
    </section>`;

  // set from script: the CSP blocks inline style attributes
  const fill = document.getElementById("usage-fill");
  if (fill) fill.style.width = pct + "%";

  loadTokens();
  document.getElementById("tok-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const out = document.getElementById("tok-new");
    try {
      const r = await postJSON("/api/account/tokens", {
        name: document.getElementById("tok-name").value,
        scope: document.getElementById("tok-scope").value,
      });
      const base = r.base_url || location.origin;
      const setup = `mkdir -p ~/.config/memport && umask 077 && cat > ~/.config/memport/token   # paste the token, then Ctrl-D
memport hooks install claude-code --remote ${base} --token-file ~/.config/memport/token`;
      out.innerHTML = `
        <div class="notice" role="status">
          <strong>Token "${escapeHtml(r.info.name)}" (${escapeHtml(r.info.scope)})</strong>
          <p class="muted">Copy it now: it won't be shown again.</p>
          <div class="field-row"><input class="mono" readonly id="tok-value" aria-label="Token">
          <button type="button" id="tok-copy">Copy</button></div>
          <p class="muted">On the machine running your agent:</p>
          <pre class="mono" id="tok-setup"></pre>
        </div>`;
      document.getElementById("tok-value").value = r.token;
      document.getElementById("tok-setup").textContent = setup;
      document.getElementById("tok-copy").addEventListener("click", async () => {
        try { await navigator.clipboard.writeText(r.token); } catch (_) { document.getElementById("tok-value").select(); document.execCommand("copy"); }
        document.getElementById("tok-copy").textContent = "Copied";
      });
      ev.target.reset();
      loadTokens();
    } catch (e) {
      out.innerHTML = errorBox(e);
    }
  });

  document.getElementById("pw-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const out = document.getElementById("pw-result");
    out.hidden = false;
    out.className = "";
    try {
      await postJSON("/api/account/password", {
        current: document.getElementById("pw-current").value,
        new: document.getElementById("pw-new").value,
      });
      out.textContent = "Password changed. Other devices are logged out.";
      ev.target.reset();
    } catch (e) {
      out.textContent = e.message;
      out.className = "error";
    }
  });
  document.getElementById("logout-all").addEventListener("click", async () => {
    if (!confirm("Log out of every device, including this one?")) return;
    try { await postJSON("/api/account/logout-all", {}); } catch (_) {}
    location.href = "/login";
  });
  document.getElementById("delete-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    if (!confirm("Delete your account and all of its memory? This can't be undone.")) return;
    const out = document.getElementById("delete-result");
    try {
      await postJSON("/api/account/delete", { password: document.getElementById("delete-pw").value });
      location.href = "/";
    } catch (e) {
      out.textContent = e.message;
      out.hidden = false;
    }
  });
}

async function loadTokens() {
  const box = document.getElementById("tok-list");
  if (!box) return;
  try {
    const toks = await api("/api/account/tokens");
    if (!toks.length) { box.innerHTML = `<p class="muted">No tokens yet.</p>`; return; }
    box.innerHTML = `<div class="table-wrap"><table>
      <thead><tr><th>name</th><th>scope</th><th>created</th><th>last used</th><th><span class="sr-only">actions</span></th></tr></thead>
      <tbody>${toks.map((t) => `<tr>
        <td>${escapeHtml(t.name)}</td>
        <td class="mono">${escapeHtml(t.scope)}</td>
        <td class="muted nowrap">${escapeHtml(relTime(Date.parse(t.created) / 1000))}</td>
        <td class="muted nowrap">${t.last_used ? escapeHtml(relTime(Date.parse(t.last_used) / 1000)) : "never"}</td>
        <td><button type="button" class="link-btn" data-revoke="${t.id}" data-name="${escapeHtml(t.name)}">revoke</button></td>
      </tr>`).join("")}</tbody></table></div>`;
    box.querySelectorAll("[data-revoke]").forEach((b) => b.addEventListener("click", async () => {
      if (!confirm(`Revoke "${b.dataset.name}"? Agents using it stop saving at once.`)) return;
      try { await sendJSON("DELETE", "/api/account/tokens/" + b.dataset.revoke); loadTokens(); }
      catch (e) { b.title = e.message; }
    }));
  } catch (e) { box.innerHTML = errorBox(e); }
}

// ---------- admin (hosted mode) ----------

async function renderAdmin() {
  app.innerHTML = `
    <div class="page-head"><h1>Admin</h1></div>
    <p class="muted">Accounts and the waitlist. Nobody's memory is visible from here.</p>
    <section class="dash-section"><h2>Waitlist</h2><div id="adm-waitlist">${loading("loading...")}</div></section>
    <div id="adm-link" aria-live="polite"></div>
    <section class="dash-section"><h2>Accounts</h2><div id="adm-users">${loading("loading...")}</div></section>`;

  function showLink(title, email, link) {
    document.getElementById("adm-link").innerHTML = `
      <div class="card notice" role="status">
        <strong>${escapeHtml(title)} for ${escapeHtml(email)}</strong>
        <p class="muted">Works once, for 7 days. Send it to them yourself; it isn't emailed.</p>
        <div class="field-row"><input class="mono" readonly value="${escapeHtml(link)}" id="adm-link-input" aria-label="Link">
        <button type="button" id="adm-copy">Copy</button></div>
      </div>`;
    const input = document.getElementById("adm-link-input");
    document.getElementById("adm-copy").addEventListener("click", async () => {
      input.select();
      try { await navigator.clipboard.writeText(link); } catch (_) { document.execCommand("copy"); }
      document.getElementById("adm-copy").textContent = "Copied";
    });
  }

  async function loadWaitlist() {
    const box = document.getElementById("adm-waitlist");
    try {
      const wl = await api("/api/admin/waitlist");
      if (!wl.length) { box.innerHTML = emptyState("Nobody's waiting.", "Requests from the landing page show up here."); return; }
      box.innerHTML = `<div class="table-wrap"><table>
        <thead><tr><th>email</th><th>note</th><th>asked</th><th>status</th><th><span class="sr-only">actions</span></th></tr></thead>
        <tbody>${wl.map((e) => `<tr>
          <td>${escapeHtml(e.email)}</td>
          <td class="value-cell">${escapeHtml(e.note)}</td>
          <td class="muted nowrap">${escapeHtml(relTime(Date.parse(e.created) / 1000))}</td>
          <td>${escapeHtml(e.status)}</td>
          <td class="nowrap">${e.status === "pending" ? `
            <button type="button" class="small" data-approve="${e.id}">Approve</button>
            <button type="button" class="link-btn" data-decline="${e.id}">decline</button>` : ""}</td>
        </tr>`).join("")}</tbody></table></div>`;
      box.querySelectorAll("[data-approve]").forEach((b) => b.addEventListener("click", async () => {
        b.disabled = true;
        try {
          const r = await postJSON(`/api/admin/waitlist/${b.dataset.approve}/approve`, {});
          showLink("Invite link", r.email, r.link);
          loadWaitlist();
          loadUsers();
        } catch (e) { b.disabled = false; b.title = e.message; }
      }));
      box.querySelectorAll("[data-decline]").forEach((b) => b.addEventListener("click", async () => {
        b.disabled = true;
        try { await postJSON(`/api/admin/waitlist/${b.dataset.decline}/decline`, {}); loadWaitlist(); }
        catch (e) { b.disabled = false; b.title = e.message; }
      }));
    } catch (e) { box.innerHTML = errorBox(e); }
  }

  async function loadUsers() {
    const box = document.getElementById("adm-users");
    try {
      const users = await api("/api/admin/users");
      box.innerHTML = `<div class="table-wrap"><table>
        <thead><tr><th>email</th><th>since</th><th>storage</th><th>password set</th><th><span class="sr-only">actions</span></th></tr></thead>
        <tbody>${users.map((u) => `<tr>
          <td>${escapeHtml(u.email)}${u.is_admin ? ' <span class="chip mono">admin</span>' : ""}</td>
          <td class="muted nowrap">${escapeHtml(relTime(Date.parse(u.created) / 1000))}</td>
          <td class="mono nowrap">${formatMB(u.usage_bytes)}</td>
          <td>${u.has_password ? "yes" : '<span class="muted">not yet</span>'}</td>
          <td><button type="button" class="link-btn" data-reset="${u.id}">new password link</button></td>
        </tr>`).join("")}</tbody></table></div>`;
      box.querySelectorAll("[data-reset]").forEach((b) => b.addEventListener("click", async () => {
        try {
          const r = await postJSON(`/api/admin/users/${b.dataset.reset}/reset-link`, {});
          showLink("Password link", r.email, r.link);
        } catch (e) { b.title = e.message; }
      }));
    } catch (e) { box.innerHTML = errorBox(e); }
  }

  loadWaitlist();
  loadUsers();
}

// "Re-embed now" on the dashboard's stale-chunk notice. Delegated, so
// it works whenever the dashboard re-renders.
document.addEventListener("click", async (ev) => {
  const btn = ev.target.closest("#dash-reembed");
  if (!btn) return;
  btn.disabled = true;
  btn.textContent = "Re-embedding...";
  try {
    const r = await postJSON("/api/reembed", {});
    btn.textContent = `Done: ${r.reembedded} re-embedded`;
    setTimeout(route, 900);
  } catch (e) {
    btn.textContent = "Failed: " + e.message;
    btn.disabled = false;
  }
});

// ---------- router ----------

function route() {
  const { path, params } = parseHash();
  setActiveNav(path);
  setNavOpen(false);
  window.scrollTo(0, 0);
  const detailMatch = path.match(/^#\/wiki\/([^/]+)\/([^/]+)$/);
  if (detailMatch) {
    renderWikiDetail(decodeURIComponent(detailMatch[1]), decodeURIComponent(detailMatch[2]));
    return;
  }
  const r = routes[path] || routes["#/"];
  document.title = r.title === "Dashboard" ? "memport" : `${r.title} / memport`;
  r.render(params);
}

window.addEventListener("hashchange", route);
showLogoutIfAuth().then(refreshShell);
if (!location.hash) history.replaceState(null, "", "#/");
route();
