// memport landing page: interface tabs, plus a live stats line when
// served by memport-web. Served as a plain static page (no API), the
// stats fetch fails quietly and the line stays hidden.

(function tabs() {
  document.querySelectorAll("[data-tabs]").forEach((root) => {
    const buttons = [...root.querySelectorAll('[role="tab"]')];
    function select(btn, focus) {
      buttons.forEach((b) => {
        const on = b === btn;
        b.setAttribute("aria-selected", String(on));
        b.tabIndex = on ? 0 : -1;
        document.getElementById(b.getAttribute("aria-controls")).hidden = !on;
      });
      if (focus) btn.focus();
    }
    buttons.forEach((btn, i) => {
      btn.addEventListener("click", () => select(btn, false));
      btn.addEventListener("keydown", (ev) => {
        const step = ev.key === "ArrowRight" ? 1 : ev.key === "ArrowLeft" ? -1 : 0;
        if (!step) return;
        ev.preventDefault();
        select(buttons[(i + step + buttons.length) % buttons.length], true);
      });
    });
  });
})();

(async function liveStats() {
  const el = document.getElementById("live-stats");
  if (!el) return;
  try {
    const res = await fetch("/api/stats");
    if (!res.ok) return;
    const s = await res.json();
    const esc = (v) => String(v).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
    el.innerHTML = `<span class="dot" aria-hidden="true"></span>
      this instance: <b>${esc(s.facts)}</b> facts / <b>${esc(s.vector_chunks)}</b> chunks /
      <b>${esc(s.wiki_pages)}</b> wiki pages / ${esc(s.embedder)}`;
    el.hidden = false;
  } catch (_) {
    // not served by memport-web: no live stats, nothing to show
  }
})();
