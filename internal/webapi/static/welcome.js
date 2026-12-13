// Set-password page for invite and reset links. The one-time token
// arrives in the URL fragment (never sent to the server in a page
// request, so never in an access log); it's read once, removed from
// the address bar, and posted to the API.
(function () {
  const token = location.hash.slice(1);
  history.replaceState(null, "", location.pathname);
  const lede = document.getElementById("welcome-lede");
  const form = document.getElementById("welcome-form");
  const errEl = document.getElementById("welcome-error");
  const fail = (msg) => { errEl.textContent = msg; errEl.hidden = false; };

  async function post(path, body) {
    const res = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    let data = {};
    try { data = await res.json(); } catch (_) {}
    if (!res.ok) throw new Error(data.error || res.statusText);
    return data;
  }

  if (!token) {
    lede.textContent = "This page needs the link you were sent.";
    return;
  }
  post("/api/link/info", { token }).then((d) => {
    lede.textContent = "";
    lede.append("For ");
    const b = document.createElement("strong");
    b.textContent = d.email;
    lede.append(b, ". This link works once.");
    document.getElementById("welcome-email").value = d.email;
    form.hidden = false;
    document.getElementById("pw1").focus();
  }).catch((e) => {
    lede.textContent = e.message + " Ask for a new one.";
  });

  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    errEl.hidden = true;
    const pw1 = document.getElementById("pw1").value;
    if (pw1 !== document.getElementById("pw2").value) return fail("The two passwords don't match.");
    const btn = form.querySelector("button");
    btn.disabled = true;
    try {
      await post("/api/link/redeem", { token, password: pw1 });
      location.href = "/app";
    } catch (e) {
      fail(e.message);
      btn.disabled = false;
    }
  });
})();
