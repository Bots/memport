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

(async function hostedOrStats() {
  let session = null;
  try {
    const res = await fetch("/api/session");
    if (res.ok) session = await res.json();
  } catch (_) {}
  if (session && session.hosted) {
    // many accounts on this server: offer the waitlist, no instance stats
    document.querySelectorAll("[data-hosted]").forEach((el) => { el.hidden = false; });
    if (session.signups) document.querySelectorAll("[data-signups]").forEach((el) => { el.hidden = false; });
    const cta = document.getElementById("top-cta");
    if (cta && !session.logged_in) cta.textContent = "Log in";
    if (!session.logged_in && !session.signups) {
      // visitors can't get an account here: send them to the download
      document.querySelectorAll("[data-app-cta]").forEach((a) => {
        a.href = "https://github.com/Bots/memport/releases/latest";
        a.textContent = "Download";
      });
    }
    joinForm();
    return;
  }
  liveStats();
})();

function joinForm() {
  const form = document.getElementById("join-form");
  const out = document.getElementById("join-result");
  if (!form) return;
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const data = new FormData(form);
    const btn = form.querySelector("button");
    btn.disabled = true;
    out.hidden = false;
    out.className = "join-result";
    try {
      const res = await fetch("/api/waitlist", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ email: data.get("email"), note: data.get("note"), website: data.get("website") }),
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(body.error || "Something went wrong; try again.");
      out.textContent = "Thanks, you're on the list. If you're let in, you'll get a link to set your password.";
      form.reset();
    } catch (e) {
      out.textContent = e.message;
      out.className = "join-result join-error";
      btn.disabled = false;
    }
  });
}

// phone menu: close it once a section is picked
document.querySelectorAll(".mnav a").forEach((a) =>
  a.addEventListener("click", () => a.closest("details")?.removeAttribute("open")));

async function liveStats() {
  const el = document.getElementById("live-stats");
  if (!el) return;
  try {
    const res = await fetch("/api/stats");
    if (!res.ok) return;
    const s = await res.json();
    const esc = (v) => String(v).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
    el.innerHTML = `<span class="dot" aria-hidden="true"></span>
      this instance: <b>${esc(s.vector_chunks)}</b> memories /
      <b>${esc(s.wiki_pages)}</b> notes / ${esc(s.embedder)}`;
    el.hidden = false;
  } catch (_) {
    // not served by memport-web: no live stats, nothing to show
  }
}
