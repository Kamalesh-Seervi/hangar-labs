// Applies the saved theme, sidebar and density before the first paint, so
// pages never flash in the wrong theme. Loaded without defer on purpose.
(function () {
  var d = document.documentElement;
  try {
    d.dataset.theme = localStorage.getItem("hangar.theme") || "dark";
    var sidebar = localStorage.getItem("hangar.sidebar");
    if (sidebar) d.dataset.sidebar = sidebar;
    var density = localStorage.getItem("hangar.density");
    if (density) d.dataset.density = density;
  } catch (e) {
    d.dataset.theme = "dark";
  }
})();
