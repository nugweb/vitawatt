// Small hover tooltip for the server-rendered SVG charts. The data tables
// under every chart remain the keyboard and screen-reader path.
(function () {
  "use strict";

  function start() {
    document.querySelectorAll("[data-chart]").forEach(function (root) {
      var tip = root.querySelector("[data-chart-tip]");
      if (!tip) return;
      function show(event) {
        var target = event.target.closest("[data-tip]");
        if (!target) {
          tip.hidden = true;
          return;
        }
        tip.textContent = target.getAttribute("data-tip") || "";
        tip.hidden = false;
      }
      root.addEventListener("pointerover", show);
      root.addEventListener("pointermove", show);
      root.addEventListener("pointerout", function () {
        tip.hidden = true;
      });
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
