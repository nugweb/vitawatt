// Live home updates over server-sent events. The browser reconnects
// automatically; the status line says so while the connection is down.
(function () {
  "use strict";

  function start() {
    var root = document.querySelector("[data-home]");
    if (!root || !("EventSource" in window)) return;
    var reconnecting = root.getAttribute("data-reconnecting") || "";

    function setText(el, value) {
      if (el && typeof value === "string") el.textContent = value;
    }

    function flowClass(kind, active, rate, reverse) {
      var cls = "flow-edge flow-edge--" + kind;
      if (active) {
        cls += " flow-edge--active flow-edge--" + (rate || "slow");
      }
      if (reverse) cls += " flow-edge--reverse";
      return cls;
    }

    function each(selector, fn) {
      root.querySelectorAll(selector).forEach(fn);
    }

    function updateFlow(flow) {
      if (!flow) return;
      var edges = [
        { key: "solar", data: flow.solar, kind: "solar" },
        { key: "home", data: flow.home, kind: "load" },
        { key: "grid", data: flow.grid, kind: "grid" }
      ];
      edges.forEach(function (edge) {
        if (edge.data) {
          each('[data-edge="' + edge.key + '"]', function (path) {
            path.setAttribute("class", flowClass(edge.kind, edge.data.active, edge.data.rate, edge.data.reverse));
            path.setAttribute("stroke-width", edge.data.active ? String(edge.data.width) : "0");
          });
        }
        each('[data-edge-label="' + edge.key + '"]', function (label) {
          setText(label, edge.data && edge.data.label);
        });
      });
      if (flow.battery) {
        var charging = !!(flow.battery.active && !flow.battery.reverse);
        var discharging = !!(flow.battery.active && flow.battery.reverse);
        each('[data-edge="battery-charge"]', function (path) {
          path.setAttribute("class", flowClass("battery", charging, flow.battery.rate, false));
          path.setAttribute("stroke-width", charging ? String(flow.battery.width) : "0");
        });
        each('[data-edge="battery-discharge"]', function (path) {
          path.setAttribute("class", flowClass("battery", discharging, flow.battery.rate, false));
          path.setAttribute("stroke-width", discharging ? String(flow.battery.width) : "0");
        });
        each('[data-edge-label="battery"]', function (label) {
          setText(label, flow.battery.label);
        });
      }
    }

    function levelClass(level) {
      if (level === "ok") return "ok";
      if (level === "danger") return "danger";
      return "warn";
    }

    function update(data) {
      if (!data) return;
      var status = root.querySelector("[data-status]");
      if (status) status.setAttribute("class", "home-status home-status--" + data.status_level);
      setText(root.querySelector("[data-status-text]"), data.condition_text);
      setText(root.querySelector("[data-status-label]"), data.level_label);
      var pill = root.querySelector("[data-status-pill]");
      if (pill) pill.setAttribute("class", "pill pill--" + levelClass(data.status_level));
      var icon = root.querySelector("[data-status-icon] use");
      if (icon && data.status_icon) {
        var href = icon.getAttribute("href") || "";
        icon.setAttribute("href", href.split("#")[0] + "#" + data.status_icon);
      }
      setText(root.querySelector("[data-updated]"), data.updated_text);
      if (data.devices && data.devices.length) {
        var byId = {};
        data.devices.forEach(function (d) { byId[d.id] = d; });
        each("[data-device]", function (node) {
          var d = byId[node.getAttribute("data-device")];
          if (!d) return;
          node.setAttribute("data-device-state", d.state || "");
          var label = node.querySelector("[data-device-state-label]");
          if (label) {
            setText(label, d.state_label);
            label.setAttribute("class", "pill pill--" + (d.pill || "info"));
          }
          var err = node.querySelector("[data-device-error]");
          if (err) {
            setText(err, d.error || "");
            err.hidden = !d.error;
          }
        });
      }
      (data.cards || []).forEach(function (card) {
        var el = root.querySelector('[data-card="' + card.kind + '"]');
        if (!el) return;
        setText(el.querySelector('[data-field="value"]'), card.value);
        setText(el.querySelector('[data-field="unit"]'), card.unit);
        setText(el.querySelector('[data-field="caption"]'), card.caption);
        var runtime = el.querySelector('[data-field="runtime"]');
        if (runtime) {
          setText(runtime, card.runtime || "");
          runtime.hidden = !card.runtime;
        }
        (card.fields || []).forEach(function (field) {
          setText(el.querySelector('[data-field="' + field.key + '"]'), field.value);
        });
      });
      updateFlow(data.flow);
    }

    var source = new EventSource("/events/stream");
    source.addEventListener("update", function (event) {
      try {
        update(JSON.parse(event.data));
      } catch (err) {
        // Ignore one malformed frame; the next update replaces it.
      }
    });
    source.onerror = function () {
      setText(root.querySelector("[data-updated]"), reconnecting);
    };
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
