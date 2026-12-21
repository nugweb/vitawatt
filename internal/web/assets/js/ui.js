// Small progressive enhancements. Everything works without JavaScript except
// the theme and language switchers, which then simply stay on their defaults.
(function () {
  "use strict";

  var YEAR = 60 * 60 * 24 * 365;

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") || "" : "";
  }

  // Fetch helper: sends the same token used by form hidden fields.
  window.vwFetch = function (url, options) {
    var opts = Object.assign({ credentials: "same-origin" }, options || {});
    var method = (opts.method || "GET").toUpperCase();
    if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
      var headers = new Headers(opts.headers || {});
      if (!headers.has("X-CSRF-Token")) headers.set("X-CSRF-Token", csrfToken());
      opts.headers = headers;
    }
    return fetch(url, opts);
  };

  function setCookie(name, value) {
    document.cookie =
      name + "=" + encodeURIComponent(value) + "; Path=/; Max-Age=" + YEAR + "; SameSite=Lax" +
      (location.protocol === "https:" ? "; Secure" : "");
  }

  // Theme: "light", "dark" or "system" (attribute removed).
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-set-theme]");
    if (!btn) return;
    var theme = btn.getAttribute("data-set-theme");
    if (theme === "system") {
      document.documentElement.removeAttribute("data-theme");
    } else {
      document.documentElement.setAttribute("data-theme", theme);
    }
    setCookie("vw_theme", theme);
    document.querySelectorAll("[data-set-theme]").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b === btn));
    });
  });

  // Language: the server reads the cookie on the next request.
  document.addEventListener("change", function (e) {
    var sel = e.target.closest("select[data-set-lang]");
    if (!sel) return;
    setCookie("vw_lang", sel.value);
    location.reload();
  });

  // Dialogs: <button data-dialog-open="id"> and <button data-dialog-close>.
  document.addEventListener("click", function (e) {
    var open = e.target.closest("[data-dialog-open]");
    if (open) {
      var dlg = document.getElementById(open.getAttribute("data-dialog-open"));
      if (dlg && typeof dlg.showModal === "function") dlg.showModal();
      return;
    }
    var close = e.target.closest("[data-dialog-close]");
    if (close) {
      var parent = close.closest("dialog");
      if (parent) parent.close();
    }
  });
})();
