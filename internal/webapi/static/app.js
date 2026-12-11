// memport-web frontend. No framework, no build step -- hand-written
// DOM and fetch(), same spirit as the rest of memport. The sidebar
// shell lives in index.html and is never re-rendered; each route
// only owns #app.

const app = document.getElementById("app");
let wikiPagesCache = [];

const routes = {
  "#/": renderDashboard,
  "#/recall": renderRecall,
  "#/remember": renderRemember,
  "#/facts": renderFacts,
  "#/wiki": renderWikiList,
  "#/review": renderReview,
};

async function api(path, opts) {
  const res = await fetch(path, opts);
  const body = await res.json();
  if (!res.ok) throw new Error(body.error || res.statusText);
  return body;
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function confidencePill(c) {
  if (!c) return "";
  return `<span class="pill pill-${escapeHtml(c)}">${escapeHtml(c)}</span>`;
}

async function loadSidebarFooter() {
  const footer = document.getElementById("sidebar-footer");
  try {
    const s = await api("/api/stats");
    footer.innerHTML = `
      <div class="embedder">${escapeHtml(s.embedder)}</div>
      <div>${escapeHtml(s.root)}</div>`;
  } catch (e) {
    footer.innerHTML = `<span class="error">${escapeHtml(e.message)}</span>`;
  }
}

function setActiveNav(hash) {
  const base = hash.startsWith("#/wiki") ? "#/wiki" : hash;
  document.querySelectorAll("#nav a").forEach((a) => {
    a.classList.toggle("active", a.dataset.route === base);
  });
}

async function renderDashboard() {
  app.innerHTML = "<h1>Dashboard</h1><p class=\"muted\">loading stats...</p>";
  try {
    const s = await api("/api/stats");
    app.innerHTML = `
      <h1>Dashboard</h1>
      <div class="stat-grid">
        <div class="stat">
          <div class="label">Facts</div>
          <div class="value">${s.facts}</div>
          <div class="sub">${escapeHtml((s.entities || []).join(", ") || "no entities yet")}</div>
        </div>
        <div class="stat">
          <div class="label">Vector chunks</div>
          <div class="value">${s.vector_chunks}</div>
          <div class="sub">${escapeHtml((s.vector_sources || []).join(", ") || "no sources yet")}</div>
        </div>
        <div class="stat">
          <div class="label">Wiki pages</div>
          <div class="value">${s.wiki_pages}</div>
          <div class="sub"><a href="#/wiki">browse &rarr;</a></div>
        </div>
        <div class="stat">
          <div class="label">Embedder</div>
          <div class="value" style="font-size:1rem">${escapeHtml(s.embedder)}</div>
          <div class="sub">${s.stale_model_chunks ? `<span class="error">${s.stale_model_chunks} stale chunk(s)</span>` : "up to date"}</div>
        </div>
      </div>
      <p class="muted mono" style="margin-top:1.5rem">root: ${escapeHtml(s.root)}</p>`;
  } catch (e) {
    app.innerHTML = `<h1>Dashboard</h1><p class="error">${escapeHtml(e.message)}</p>`;
  }
}

async function renderRecall() {
  app.innerHTML = `
    <h1>Recall</h1>
    <form id="recall-form">
      <div class="field-row">
        <input name="q" placeholder="what do you want to recall?" size="48" required>
        <button type="submit">Search</button>
      </div>
    </form>
    <div id="recall-results"></div>`;
  document.getElementById("recall-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const q = new FormData(ev.target).get("q");
    const out = document.getElementById("recall-results");
    out.innerHTML = "<p class=\"muted\">searching...</p>";
    try {
      const r = await api("/api/recall?q=" + encodeURIComponent(q));
      out.innerHTML = renderRecallResult(r);
    } catch (e) {
      out.innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  });
}

function renderRecallResult(r) {
  const facts = (r.Facts || []).map(f => `<li class="mono">${escapeHtml(f.Entity)}.${escapeHtml(f.Key)} = ${escapeHtml(f.Value)}</li>`).join("");
  const hits = (r.VectorHits || []).map(h => `<li><span class="mono muted">(${h.Score.toFixed(2)})</span> ${escapeHtml(h.Text)}</li>`).join("");
  const wiki = (r.WikiMatches || []).map(w => `<li><a href="#/wiki/${encodeURIComponent(w.Category)}/${encodeURIComponent(w.Slug)}" class="mono">${escapeHtml(w.Category)}/${escapeHtml(w.Slug)}</a> -- ${escapeHtml(w.Line)}</li>`).join("");
  if (!facts && !hits && !wiki) return "<p class=\"muted\">(nothing found)</p>";
  return `
    ${facts ? `<div class="card"><h3>Known facts</h3><ul>${facts}</ul></div>` : ""}
    ${hits ? `<div class="card"><h3>Related memories</h3><ul>${hits}</ul></div>` : ""}
    ${wiki ? `<div class="card"><h3>Wiki pages</h3><ul>${wiki}</ul></div>` : ""}`;
}

async function renderRemember() {
  app.innerHTML = `
    <h1>Remember</h1>
    <form id="remember-form">
      <p><textarea name="text" rows="4" cols="56" placeholder="what do you want to remember?" required></textarea></p>
      <div class="field-row">
        <input name="entity" placeholder="entity (defaults to self)" size="24">
        <button type="submit">Remember</button>
      </div>
    </form>
    <div id="remember-result"></div>`;
  document.getElementById("remember-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(ev.target);
    const out = document.getElementById("remember-result");
    out.innerHTML = "<p class=\"muted\">storing...</p>";
    try {
      const r = await api("/api/remember", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text: data.get("text"), entity: data.get("entity") }),
      });
      out.innerHTML = `<div class="card">
        <p><strong>stored:</strong> ${r.stored}</p>
        ${r.facts_written && r.facts_written.length ? `<p class="mono">facts written: ${r.facts_written.map(escapeHtml).join(", ")}</p>` : ""}
        <p class="muted">vector chunks embedded: ${r.vector_chunks}</p>
        ${r.wiki_suggested ? `<p>${confidencePill("low")} wiki page suggested: ${escapeHtml(r.wiki_title_hint || "(untitled)")}, needs review</p>` : ""}
      </div>`;
      ev.target.reset();
    } catch (e) {
      out.innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  });
}

async function renderFacts() {
  app.innerHTML = `
    <h1>Facts</h1>
    <form id="facts-filter">
      <div class="field-row">
        <input name="entity" placeholder="filter by entity (optional)" size="20">
        <button type="submit" class="secondary">Filter</button>
      </div>
    </form>
    <form id="facts-add">
      <div class="field-row">
        <input name="entity" placeholder="entity" size="12" required>
        <input name="key" placeholder="key" size="16" required>
        <input name="value" placeholder="value" size="20" required>
        <button type="submit">Set</button>
      </div>
    </form>
    <div id="facts-table" class="muted">loading...</div>`;

  async function load(entity) {
    const table = document.getElementById("facts-table");
    try {
      const path = "/api/facts" + (entity ? "?entity=" + encodeURIComponent(entity) : "");
      const facts = await api(path);
      if (!facts.length) { table.innerHTML = "<p class=\"muted\">no facts yet.</p>"; return; }
      const rows = facts.map(f => `<tr><td>${escapeHtml(f.Entity)}</td><td>${escapeHtml(f.Key)}</td><td>${escapeHtml(f.Value)}</td><td class="muted">${escapeHtml(f.Source)}</td></tr>`).join("");
      table.innerHTML = `<table><tr><th>entity</th><th>key</th><th>value</th><th>source</th></tr>${rows}</table>`;
    } catch (e) {
      table.innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  }

  document.getElementById("facts-filter").addEventListener("submit", (ev) => {
    ev.preventDefault();
    load(new FormData(ev.target).get("entity"));
  });
  document.getElementById("facts-add").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(ev.target);
    try {
      await api("/api/facts", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ entity: data.get("entity"), key: data.get("key"), value: data.get("value") }),
      });
      ev.target.reset();
      load();
    } catch (e) {
      document.getElementById("facts-table").innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  });

  load();
}

async function renderWikiList() {
  app.innerHTML = "<h1>Wiki</h1><p class=\"muted\">loading...</p>";
  try {
    const pages = await api("/api/wiki/pages");
    wikiPagesCache = pages;
    if (!pages.length) {
      app.innerHTML = "<h1>Wiki</h1><p class=\"muted\">no wiki pages yet.</p>";
      return;
    }
    const byCategory = {};
    for (const p of pages) {
      (byCategory[p.category] = byCategory[p.category] || []).push(p);
    }
    const sections = Object.keys(byCategory).sort().map((cat) => {
      const items = byCategory[cat].map((p) => `<li>
        <a href="#/wiki/${encodeURIComponent(p.category)}/${encodeURIComponent(p.slug)}">${escapeHtml(p.title || p.slug)}</a>
        ${confidencePill(p.confidence)}
      </li>`).join("");
      return `<h3>${escapeHtml(cat)}</h3><ul>${items}</ul>`;
    }).join("");
    app.innerHTML = `<h1>Wiki</h1>${sections}`;
  } catch (e) {
    app.innerHTML = `<h1>Wiki</h1><p class="error">${escapeHtml(e.message)}</p>`;
  }
}

// Minimal markdown: headers, bold, [[wikilinks]] resolved against
// wikiPagesCache, paragraphs. Not a full renderer -- memport's wiki
// pages are plain, mechanically-generated markdown, not arbitrary
// documents, so this covers what actually shows up in one.
function renderMarkdownBody(raw, linkIndex) {
  let text = escapeHtml(raw || "");
  text = text.replace(/^### (.*)$/gm, "<h3>$1</h3>");
  text = text.replace(/^## (.*)$/gm, "<h2>$1</h2>");
  text = text.replace(/^# (.*)$/gm, "<h1>$1</h1>");
  text = text.replace(/\*\*(.+?)\*\*/g, "<strong>$1</strong>");
  text = text.replace(/\[\[([^\]|]+)(?:\|([^\]]+))?\]\]/g, (_m, slug, label) => {
    slug = slug.trim();
    const display = (label || slug).trim();
    const target = linkIndex[slug];
    if (target) {
      return `<a href="#/wiki/${encodeURIComponent(target.category)}/${encodeURIComponent(target.slug)}">${display}</a>`;
    }
    return `<span title="page not found in wiki index">[[${display}]]</span>`;
  });
  return text.split(/\n\n+/).map((block) => {
    block = block.trim();
    if (!block) return "";
    if (block.startsWith("<h")) return block;
    return `<p>${block.replace(/\n/g, "<br>")}</p>`;
  }).join("\n");
}

async function renderWikiDetail(category, slug) {
  app.innerHTML = "<h1>Wiki</h1><p class=\"muted\">loading...</p>";
  try {
    if (!wikiPagesCache.length) wikiPagesCache = await api("/api/wiki/pages");
    const linkIndex = {};
    for (const p of wikiPagesCache) linkIndex[p.slug] = { category: p.category, slug: p.slug };

    const page = await api(`/api/wiki/pages/${encodeURIComponent(category)}/${encodeURIComponent(slug)}`);
    const rendered = renderMarkdownBody(page.body, linkIndex);
    app.innerHTML = `
      <a href="#/wiki" class="back-link">&larr; back to wiki</a>
      <h1>${escapeHtml(page.title || slug)} ${confidencePill(page.confidence)}</h1>
      <p class="muted mono">tags: ${escapeHtml((page.tags || []).join(", ") || "none")}</p>
      <div class="card page-body">${rendered}</div>
      <details><summary>raw markdown</summary><pre>${escapeHtml(page.body)}</pre></details>`;
  } catch (e) {
    app.innerHTML = `<h1>Wiki</h1><p class="error">${escapeHtml(e.message)}</p>`;
  }
}

async function renderReview() {
  app.innerHTML = "<h1>Review</h1><p class=\"muted\">loading...</p>";
  await loadReview();
}

async function loadReview() {
  try {
    const pending = await api("/api/wiki/review");
    if (!pending.length) {
      app.innerHTML = "<h1>Review</h1><p class=\"muted\">nothing waiting on review.</p>";
      return;
    }
    const cards = pending.map((p) => `
      <div class="card">
        <h3>${escapeHtml(p.Title || p.Slug)} ${confidencePill(p.Confidence)}</h3>
        <p class="muted mono">
          <a href="#/wiki/${encodeURIComponent(p.Category)}/${encodeURIComponent(p.Slug)}">${escapeHtml(p.Category)}/${escapeHtml(p.Slug)}</a>
          -- ${p.AgeDays} day(s) old
        </p>
        <button class="confirm-btn" data-category="${escapeHtml(p.Category)}" data-slug="${escapeHtml(p.Slug)}">Confirm</button>
      </div>`).join("");
    app.innerHTML = `<h1>Review</h1><p class="muted">${pending.length} page(s) still auto-filed, waiting on a human.</p>${cards}`;
    document.querySelectorAll(".confirm-btn").forEach((btn) => {
      btn.addEventListener("click", async () => {
        btn.disabled = true;
        btn.textContent = "confirming...";
        try {
          await api("/api/wiki/confirm", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ category: btn.dataset.category, slug: btn.dataset.slug }),
          });
          loadReview();
        } catch (e) {
          btn.disabled = false;
          btn.textContent = "Confirm (failed, retry)";
        }
      });
    });
  } catch (e) {
    app.innerHTML = `<h1>Review</h1><p class="error">${escapeHtml(e.message)}</p>`;
  }
}

function route() {
  const hash = location.hash || "#/";
  setActiveNav(hash);
  const detailMatch = hash.match(/^#\/wiki\/([^/]+)\/([^/]+)$/);
  if (detailMatch) {
    renderWikiDetail(decodeURIComponent(detailMatch[1]), decodeURIComponent(detailMatch[2]));
    return;
  }
  const render = routes[hash] || routes["#/"];
  render();
}

window.addEventListener("hashchange", route);
window.addEventListener("DOMContentLoaded", () => {
  loadSidebarFooter();
  route();
});
if (!location.hash) location.hash = "#/";
route();
