// Carries ?next= into the form and shows the login error, if any.
// The server re-checks next, so this is convenience, not security.
(function () {
  const params = new URLSearchParams(location.search);
  const next = params.get("next");
  if (next && next.startsWith("/") && !next.startsWith("//")) {
    document.getElementById("next").value = next;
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
