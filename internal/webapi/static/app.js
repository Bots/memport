// memport-web frontend, phase 1: plain, unstyled, proving the API
// loop end to end. No framework, no build step -- hand-written DOM
// and fetch(), same spirit as the rest of memport.

const app = document.getElementById("app");

const routes = {
  "#/": renderDashboard,
  "#/recall": renderRecall,
  "#/remember": renderRemember,
  "#/facts": renderFacts,
};

function nav() {
  return `<nav>
    <a href="#/">Dashboard</a>
    <a href="#/recall">Recall</a>
    <a href="#/remember">Remember</a>
    <a href="#/facts">Facts</a>
  </nav><hr>`;
}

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

async function renderDashboard() {
  app.innerHTML = nav() + "<h1>memport</h1><p>loading stats...</p>";
  try {
    const s = await api("/api/stats");
    app.innerHTML = nav() + `
      <h1>memport</h1>
      <div class="card">
        <p><strong>root:</strong> ${escapeHtml(s.root)}</p>
        <p><strong>embedder:</strong> ${escapeHtml(s.embedder)}</p>
        <p><strong>facts:</strong> ${s.facts} (entities: ${escapeHtml((s.entities || []).join(", ") || "none")})</p>
        <p><strong>vector chunks:</strong> ${s.vector_chunks} (sources: ${escapeHtml((s.vector_sources || []).join(", ") || "none")})</p>
        <p><strong>wiki pages:</strong> ${s.wiki_pages}</p>
        ${s.stale_model_chunks ? `<p class="error">${s.stale_model_chunks} chunk(s) embedded with a different model than the one active now</p>` : ""}
      </div>`;
  } catch (e) {
    app.innerHTML = nav() + `<p class="error">${escapeHtml(e.message)}</p>`;
  }
}

async function renderRecall() {
  app.innerHTML = nav() + `
    <h1>Recall</h1>
    <form id="recall-form">
      <input name="q" placeholder="what do you want to recall?" size="50" required>
      <button type="submit">Search</button>
    </form>
    <div id="recall-results"></div>`;
  document.getElementById("recall-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const q = new FormData(ev.target).get("q");
    const out = document.getElementById("recall-results");
    out.innerHTML = "<p>searching...</p>";
    try {
      const r = await api("/api/recall?q=" + encodeURIComponent(q));
      out.innerHTML = renderRecallResult(r);
    } catch (e) {
      out.innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  });
}

function renderRecallResult(r) {
  const facts = (r.Facts || []).map(f => `<li>${escapeHtml(f.Entity)}.${escapeHtml(f.Key)} = ${escapeHtml(f.Value)}</li>`).join("");
  const hits = (r.VectorHits || []).map(h => `<li>(${h.Score.toFixed(2)}) ${escapeHtml(h.Text)}</li>`).join("");
  const wiki = (r.WikiMatches || []).map(w => `<li>[${escapeHtml(w.Category)}/${escapeHtml(w.Slug)}] ${escapeHtml(w.Line)}</li>`).join("");
  if (!facts && !hits && !wiki) return "<p>(nothing found)</p>";
  return `
    ${facts ? `<div class="card"><h3>Known facts</h3><ul>${facts}</ul></div>` : ""}
    ${hits ? `<div class="card"><h3>Related memories</h3><ul>${hits}</ul></div>` : ""}
    ${wiki ? `<div class="card"><h3>Wiki pages</h3><ul>${wiki}</ul></div>` : ""}`;
}

async function renderRemember() {
  app.innerHTML = nav() + `
    <h1>Remember</h1>
    <form id="remember-form">
      <p><textarea name="text" rows="4" cols="60" placeholder="what do you want to remember?" required></textarea></p>
      <p>entity: <input name="entity" placeholder="self" size="20"></p>
      <button type="submit">Remember</button>
    </form>
    <div id="remember-result"></div>`;
  document.getElementById("remember-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(ev.target);
    const out = document.getElementById("remember-result");
    out.innerHTML = "<p>storing...</p>";
    try {
      const r = await api("/api/remember", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text: data.get("text"), entity: data.get("entity") }),
      });
      out.innerHTML = `<div class="card">
        <p><strong>stored:</strong> ${r.stored}</p>
        ${r.facts_written && r.facts_written.length ? `<p>facts written: ${r.facts_written.map(escapeHtml).join(", ")}</p>` : ""}
        <p>vector chunks embedded: ${r.vector_chunks}</p>
        ${r.wiki_suggested ? `<p>wiki page suggested: ${escapeHtml(r.wiki_title_hint || "(untitled)")} (confidence: low, needs review)</p>` : ""}
      </div>`;
      ev.target.reset();
    } catch (e) {
      out.innerHTML = `<p class="error">${escapeHtml(e.message)}</p>`;
    }
  });
}

async function renderFacts() {
  app.innerHTML = nav() + `
    <h1>Facts</h1>
    <form id="facts-filter">
      <input name="entity" placeholder="filter by entity (optional)" size="20">
      <button type="submit">Filter</button>
    </form>
    <form id="facts-add">
      <input name="entity" placeholder="entity" size="12" required>
      <input name="key" placeholder="key" size="16" required>
      <input name="value" placeholder="value" size="20" required>
      <button type="submit">Set</button>
    </form>
    <div id="facts-table">loading...</div>`;

  async function load(entity) {
    const table = document.getElementById("facts-table");
    try {
      const path = "/api/facts" + (entity ? "?entity=" + encodeURIComponent(entity) : "");
      const facts = await api(path);
      if (!facts.length) { table.innerHTML = "<p>no facts yet.</p>"; return; }
      const rows = facts.map(f => `<tr><td>${escapeHtml(f.Entity)}</td><td>${escapeHtml(f.Key)}</td><td>${escapeHtml(f.Value)}</td><td>${escapeHtml(f.Source)}</td></tr>`).join("");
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

function route() {
  const render = routes[location.hash] || routes["#/"];
  render();
}

window.addEventListener("hashchange", route);
window.addEventListener("DOMContentLoaded", route);
if (!location.hash) location.hash = "#/";
route();
