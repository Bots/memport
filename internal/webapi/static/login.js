// Carries ?next= into the form and shows the login error, if any.
// The server re-checks next, so this is convenience, not security.
(function () {
  const params = new URLSearchParams(location.search);
  // Browsers keep the #fragment across the redirect to /login but
  // never send it to the server, so fold it back into next here.
  let next = params.get("next") || "/app";
  if (location.hash && !next.includes("#")) next += location.hash;
  if (next.startsWith("/") && !next.startsWith("//")) {
    document.getElementById("next").value = next;
    // keep it across a failed attempt too
    document.getElementById("login-form").action = "/login?" + new URLSearchParams({ next });
  }
  const messages = {
    bad: "Wrong password.",
    locked: "Too many failed attempts. Try again in 15 minutes.",
  };
  const err = params.get("error");
  if (err) {
    const el = document.getElementById("login-error");
    el.textContent = messages[err] || "Login failed.";
    el.hidden = false;
  }
})();
