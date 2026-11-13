// Theme toggle. The stored choice overrides the OS setting; nothing else is remembered.
(function () {
  var root = document.documentElement;
  var key = "spwn-theme";
  try {
    var saved = localStorage.getItem(key);
    if (saved === "light" || saved === "dark") root.setAttribute("data-theme", saved);
  } catch (e) {}

  function current() {
    var t = root.getAttribute("data-theme");
    if (t) return t;
    return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  document.addEventListener("DOMContentLoaded", function () {
    var btn = document.querySelector(".theme-toggle");
    if (!btn) return;
    function label() { btn.setAttribute("aria-label", current() === "dark" ? "Switch to light theme" : "Switch to dark theme"); }
    label();
    btn.addEventListener("click", function () {
      var next = current() === "dark" ? "light" : "dark";
      root.setAttribute("data-theme", next);
      try { localStorage.setItem(key, next); } catch (e) {}
      label();
    });

    // The docs menu is open on wide screens and collapsed on phones.
    var menu = document.querySelector(".sidebar details");
    if (menu) {
      var wide = window.matchMedia("(min-width: 901px)");
      var sync = function () { menu.open = wide.matches; };
      sync(); wide.addEventListener("change", sync);
    }

    // Heading anchors in the docs.
    document.querySelectorAll("article.doc h2[id], article.doc h3[id]").forEach(function (h) {
      var a = document.createElement("a");
      a.className = "anchor"; a.href = "#" + h.id; a.textContent = "#"; a.setAttribute("aria-label", "Link to this section");
      h.appendChild(a);
    });
  });
})();
