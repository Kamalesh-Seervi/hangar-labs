// hangar dashboard: progressive enhancement on top of server-rendered HTML
// and htmx. No inline scripts, no eval (strict CSP). Every feature works
// without this file; it adds the theme switcher, toasts, styled dialogs,
// the command palette, keyboard shortcuts, live counters, the YAML editor
// and the console.
(function () {
  "use strict";

  var $ = function (sel, root) { return (root || document).querySelector(sel); };
  var $$ = function (sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); };
  var root = document.documentElement;

  function on(type, selector, handler) {
    document.addEventListener(type, function (e) {
      var el = e.target && e.target.closest ? e.target.closest(selector) : null;
      if (el) handler(e, el);
    });
  }
  function store(key, value) {
    try {
      if (value === undefined) return localStorage.getItem(key);
      if (value === null) localStorage.removeItem(key); else localStorage.setItem(key, value);
    } catch (e) { /* private mode */ }
    return null;
  }
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = text;
    return n;
  }
  // icon clones an inline SVG icon rendered by the server into <template id="icons">.
  function icon(name) {
    var t = document.getElementById("icon-" + name);
    return t ? t.content.firstElementChild.cloneNode(true) : el("span");
  }

  /* ---------- Theme, sidebar, density ---------- */
  function setTheme(theme) {
    root.dataset.theme = theme;
    store("hangar.theme", theme);
    $$("[data-theme-set]").forEach(function (b) { b.setAttribute("aria-pressed", String(b.dataset.themeSet === theme)); });
  }
  on("click", "[data-theme-set]", function (e, b) { e.preventDefault(); setTheme(b.dataset.themeSet); });
  on("click", "[data-action=toggle-sidebar]", function (e) {
    e.preventDefault();
    var collapsed = root.dataset.sidebar === "collapsed";
    if (collapsed) delete root.dataset.sidebar; else root.dataset.sidebar = "collapsed";
    store("hangar.sidebar", collapsed ? null : "collapsed");
  });
  on("click", "[data-action=toggle-nav]", function (e) {
    e.preventDefault();
    if (root.dataset.nav === "open") delete root.dataset.nav; else root.dataset.nav = "open";
  });
  on("click", ".scrim", function () { delete root.dataset.nav; });
  on("click", "[data-density-set]", function (e, b) {
    e.preventDefault();
    var d = b.dataset.densitySet;
    if (d === "comfortable") { delete root.dataset.density; store("hangar.density", null); } else { root.dataset.density = d; store("hangar.density", d); }
  });

  /* ---------- Menus ---------- */
  document.addEventListener("click", function (e) {
    $$("details.menu[open]").forEach(function (d) { if (!d.contains(e.target)) d.removeAttribute("open"); });
  });
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") $$("details.menu[open]").forEach(function (d) { d.removeAttribute("open"); });
  });

  /* ---------- Toasts ---------- */
  var toastIcons = { ok: "circle-check", bad: "circle-x", warn: "triangle-alert", info: "info" };
  function toast(t) {
    var box = $("#toasts");
    if (!box || !t) return;
    var level = t.level || "info";
    var n = el("div", "toast " + level);
    n.setAttribute("role", level === "bad" ? "alert" : "status");
    n.appendChild(icon(toastIcons[level] || "info"));
    var body = el("div", "grow");
    if (t.title) body.appendChild(el("div", "t-title", t.title));
    if (t.message) body.appendChild(el("div", "t-msg", t.message));
    (t.hints || []).forEach(function (h) { body.appendChild(el("div", "t-msg mono", "↳ " + h)); });
    n.appendChild(body);
    var close = el("button", "btn btn-ghost btn-icon btn-sm close");
    close.type = "button";
    close.setAttribute("aria-label", "Dismiss");
    close.appendChild(icon("x"));
    n.appendChild(close);
    box.appendChild(n);
    var gone = false;
    function dismiss() {
      if (gone) return;
      gone = true;
      n.classList.add("leaving");
      setTimeout(function () { n.remove(); }, 220);
    }
    close.addEventListener("click", dismiss);
    if (level !== "bad") setTimeout(dismiss, t.timeout || 4500);
    while (box.children.length > 5) box.firstElementChild.remove();
  }
  window.hangarToast = toast;
  document.body.addEventListener("hangar:toast", function (e) { toast(e.detail && e.detail.value ? e.detail.value : e.detail); });
  document.body.addEventListener("htmx:sendError", function () {
    toast({ level: "bad", title: "Cannot reach hangar", message: "The server did not answer. Is 'hangar ui' or the service still running?" });
  });
  document.body.addEventListener("htmx:responseError", function (e) {
    var xhr = e.detail.xhr;
    // The server already explained the failure with a toast.
    if (xhr && xhr.getResponseHeader("HX-Trigger")) return;
    if (xhr && xhr.status === 401) {
      showBanner("signed-out", "bad", "Your session ended.", "Open the dashboard again with the link printed by 'hangar ui'.");
      return;
    }
    toast({ level: "bad", title: "Request failed (" + (xhr ? xhr.status : "?") + ")", message: xhr && xhr.responseText ? xhr.responseText.slice(0, 300) : "" });
  });

  /* ---------- Banners ---------- */
  function showBanner(id, level, title, text) {
    var holder = $("#banners");
    if (!holder) return;
    var b = document.getElementById("banner-" + id);
    if (!b) {
      b = el("div", "banner " + level);
      b.id = "banner-" + id;
      holder.appendChild(b);
    }
    b.textContent = "";
    b.appendChild(icon(level === "bad" ? "wifi-off" : "info"));
    b.appendChild(el("strong", null, title));
    b.appendChild(el("span", "grow", text));
  }
  function hideBanner(id) {
    var b = document.getElementById("banner-" + id);
    if (b) b.remove();
  }

  /* ---------- Dialogs ---------- */
  function openDialogs(scope) {
    $$("dialog[data-autoshow]", scope).forEach(function (d) {
      if (!d.open) d.showModal();
      d.addEventListener("close", function () { if (d.hasAttribute("data-remove-on-close")) d.remove(); }, { once: true });
      var focus = d.querySelector("[autofocus]");
      if (focus) focus.focus();
    });
  }
  document.body.addEventListener("htmx:afterSettle", function (e) { openDialogs(e.target); });
  on("click", "[data-close]", function (e, b) {
    e.preventDefault();
    var d = b.closest("dialog");
    if (d) d.close();
  });
  on("click", "[data-open-dialog]", function (e, b) {
    e.preventDefault();
    var d = $(b.dataset.openDialog);
    if (d && !d.open) d.showModal();
  });
  // Clicking the backdrop closes modals and drawers.
  document.addEventListener("click", function (e) {
    if (e.target.tagName === "DIALOG" && (e.target.classList.contains("modal") || e.target.classList.contains("drawer"))) {
      var r = e.target.getBoundingClientRect();
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) e.target.close();
    }
  });
  // A dialog that closes after a successful form submission inside it.
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var d = e.target.closest && e.target.closest("dialog[data-close-on-success]");
    if (d && e.detail.successful && !e.detail.xhr.getResponseHeader("HX-Retarget")) d.close();
  });

  // Styled confirmations for hx-confirm.
  document.body.addEventListener("htmx:confirm", function (e) {
    if (!e.detail.question) return;
    var d = $("#confirm-dialog");
    if (!d) return;
    e.preventDefault();
    $("#confirm-text", d).textContent = e.detail.question;
    var ok = $("#confirm-ok", d);
    var danger = e.detail.elt.hasAttribute("data-danger");
    ok.className = "btn " + (danger ? "btn-danger solid" : "btn-primary");
    ok.textContent = e.detail.elt.getAttribute("data-confirm-label") || "Continue";
    var done = function () { d.close(); e.detail.issueRequest(true); };
    ok.onclick = done;
    d.showModal();
    ok.focus();
  });

  /* ---------- Copy to clipboard ---------- */
  on("click", "[data-copy], [data-copy-from]", function (e, b) {
    e.preventDefault();
    var text = b.dataset.copy;
    if (b.dataset.copyFrom) {
      var src = $(b.dataset.copyFrom);
      text = src ? (src.value !== undefined && src.tagName !== "PRE" && src.tagName !== "DIV" ? src.value : src.textContent) : "";
    }
    if (!navigator.clipboard) { toast({ level: "warn", title: "Copy is unavailable", message: "Select the text and copy it manually." }); return; }
    navigator.clipboard.writeText(text || "").then(function () {
      toast({ level: "ok", title: b.dataset.copyLabel || "Copied to the clipboard", timeout: 1800 });
    });
  });

  // Suggestion chips fill an input instead of copying.
  on("click", "[data-fill]", function (e, b) {
    e.preventDefault();
    var t = $(b.dataset.fillTarget);
    if (!t) return;
    t.value = b.dataset.fill;
    t.focus();
  });

  /* ---------- Relative times ---------- */
  function rel(t) {
    var s = Math.round((Date.now() - t) / 1000);
    var future = s < 0;
    s = Math.abs(s);
    var v = s < 60 ? s + "s" : s < 3600 ? Math.floor(s / 60) + "m" : s < 172800 ? Math.floor(s / 3600) + "h" : Math.floor(s / 86400) + "d";
    return future ? "in " + v : v + " ago";
  }
  function refreshTimes(scope) {
    $$("time[data-rel]", scope).forEach(function (t) {
      var d = Date.parse(t.getAttribute("datetime"));
      if (!isNaN(d)) {
        t.textContent = rel(d);
        if (!t.title) t.title = new Date(d).toLocaleString();
      }
    });
  }
  setInterval(refreshTimes, 30000);
  document.body.addEventListener("htmx:afterSettle", function (e) { refreshTimes(e.target); });

  /* ---------- Auto-scrolling logs ---------- */
  function autoscroll(scope) {
    $$("[data-autoscroll]", scope).forEach(function (box) {
      if (box._auto) return;
      box._auto = true;
      var stick = true;
      box.addEventListener("scroll", function () { stick = box.scrollHeight - box.scrollTop - box.clientHeight < 40; });
      new MutationObserver(function () { if (stick) box.scrollTop = box.scrollHeight; }).observe(box, { childList: true, subtree: true });
      box.scrollTop = box.scrollHeight;
    });
  }

  /* ---------- Client-side filtering ---------- */
  on("input", "[data-filter]", function (e, input) {
    var q = input.value.trim().toLowerCase();
    var items = $$(input.dataset.filter);
    items.forEach(function (item) {
      item.hidden = q !== "" && item.textContent.toLowerCase().indexOf(q) < 0;
    });
    // Show the first match, not wherever a scrolling list was left.
    var box = items.length ? items[0].parentElement : null;
    if (box && box.scrollHeight > box.clientHeight) box.scrollTop = 0;
  });
  // Enter in a filter box filters; it must not submit the form around it.
  on("keydown", "[data-filter]", function (e) {
    if (e.key === "Enter") e.preventDefault();
  });

  /* ---------- Client tabs ---------- */
  on("click", "[data-tab]", function (e, b) {
    e.preventDefault();
    var group = b.closest("[data-tabs]");
    if (!group) return;
    $$("[data-tab]", group).forEach(function (t) { t.classList.toggle("active", t === b); t.setAttribute("aria-selected", String(t === b)); });
    var scope = group.parentElement;
    $$("[data-tab-panel]", scope).forEach(function (p) { p.hidden = p.dataset.tabPanel !== b.dataset.tab; });
  });

  /* ---------- Live counters and refreshes (/events/live) ---------- */
  var live = { es: null, failures: 0 };
  function setCount(name, value) {
    $$("[data-live-count='" + name + "']").forEach(function (n) {
      n.textContent = value > 0 ? String(value) : "";
      n.hidden = !(value > 0);
    });
  }
  function renderActivity(jobs) {
    var list = $("#activity-list");
    if (!list) return;
    list.textContent = "";
    if (!jobs || jobs.length === 0) {
      list.appendChild(el("div", "palette-empty", "No running jobs."));
      return;
    }
    jobs.forEach(function (j) {
      var a = el("a", "menu-item");
      a.href = "/jobs/" + j.id;
      a.appendChild(el("span", "spinner"));
      var body = el("div", "grow");
      body.appendChild(el("div", null, j.kind + (j.lab ? " · " + j.lab : "")));
      var p = el("progress", "progress");
      p.max = 100;
      p.value = j.progress || 0;
      body.appendChild(p);
      a.appendChild(body);
      a.appendChild(el("span", "mono muted", (j.progress || 0) + "%"));
      list.appendChild(a);
    });
  }
  function connectLive() {
    if (!window.EventSource || !$("body[data-live]")) return;
    var es = new EventSource("/events/live");
    live.es = es;
    es.addEventListener("open", function () {
      if (live.failures > 0) hideBanner("offline");
      live.failures = 0;
    });
    es.addEventListener("counts", function (e) {
      var c;
      try { c = JSON.parse(e.data); } catch (err) { return; }
      setCount("problems", c.problems);
      setCount("critical", c.critical);
      setCount("approvals", c.approvals);
      setCount("jobs", c.running ? c.running.length : 0);
      renderActivity(c.running);
      $$("[data-live-lamp=jobs]").forEach(function (l) { l.className = "lamp " + (c.running && c.running.length ? "accent live" : "ok"); });
    });
    es.addEventListener("refresh", function (e) {
      (e.data || "").split(",").forEach(function (topic) {
        if (topic && window.htmx) window.htmx.trigger(document.body, "live:" + topic.trim());
      });
    });
    es.addEventListener("error", function () {
      live.failures++;
      if (live.failures >= 2) {
        showBanner("offline", "bad", "Connection lost.", "Reconnecting to the hangar server…");
        fetch("/healthz", { cache: "no-store" }).then(function (r) {
          if (r.ok) {
            return fetch("/api/v1/session", { cache: "no-store" }).then(function (s) {
              if (s.status === 401) {
                es.close();
                showBanner("offline", "bad", "Your session ended.", "Open the dashboard again with the link printed by 'hangar ui'.");
              }
            });
          }
          return null;
        }).catch(function () { /* still offline */ });
      }
    });
  }

  /* ---------- Command palette ---------- */
  var pal = { items: null, at: 0, sel: 0, shown: [] };
  function fuzzy(q, text) {
    q = q.toLowerCase();
    text = text.toLowerCase();
    if (!q) return 1;
    var i = text.indexOf(q);
    if (i >= 0) return 100 - i;
    var score = 0, pos = 0;
    for (var k = 0; k < q.length; k++) {
      var f = text.indexOf(q[k], pos);
      if (f < 0) return 0;
      score += f === pos ? 3 : 1;
      pos = f + 1;
    }
    return score;
  }
  function paletteRender() {
    var d = $("#palette");
    var input = $("#palette-q", d);
    var q = input.value.trim();
    var out = $("#palette-results", d);
    out.textContent = "";
    input.removeAttribute("aria-activedescendant");
    var scored = (pal.items || []).map(function (it) {
      return { it: it, s: Math.max(fuzzy(q, it.title), fuzzy(q, (it.group || "") + " " + (it.keywords || "")) * 0.6) };
    }).filter(function (x) { return x.s > 0 && (q || !x.it.searchOnly); });
    if (q) scored.sort(function (a, b) { return b.s - a.s; });
    pal.shown = scored.slice(0, 60).map(function (x) { return x.it; });
    if (pal.shown.length === 0) {
      out.appendChild(el("div", "palette-empty", pal.items ? "Nothing matches “" + q + "”." : "Loading…"));
      return;
    }
    pal.sel = Math.min(pal.sel, pal.shown.length - 1);
    var lastGroup = null;
    pal.shown.forEach(function (it, i) {
      if (!q && it.group !== lastGroup) {
        out.appendChild(el("div", "palette-group", it.group));
        lastGroup = it.group;
      }
      var row = el("div", "palette-item");
      row.id = "palette-opt-" + i;
      row.setAttribute("role", "option");
      row.setAttribute("aria-selected", String(i === pal.sel));
      row.dataset.index = String(i);
      row.appendChild(icon(it.icon || "arrow-right"));
      row.appendChild(el("span", "grow truncate", it.title));
      if (it.hint) row.appendChild(el("span", "hint", it.hint));
      out.appendChild(row);
    });
    var cur = $(".palette-item[aria-selected=true]", out);
    if (cur) {
      input.setAttribute("aria-activedescendant", cur.id);
      cur.scrollIntoView({ block: "nearest" });
    }
  }
  function paletteRun(it) {
    if (!it) return;
    $("#palette").close();
    if (it.theme) { setTheme(it.theme); return; }
    if (it.post && window.htmx) {
      window.htmx.ajax("POST", it.post, { values: it.values || {}, swap: "none", source: document.body });
      return;
    }
    if (it.href) window.location.href = it.href;
  }
  function paletteOpen() {
    var d = $("#palette");
    if (!d) return;
    $("#palette-q", d).value = "";
    pal.sel = 0;
    d.showModal();
    $("#palette-q", d).focus();
    paletteRender();
    if (!pal.items || Date.now() - pal.at > 60000) {
      fetch("/api/v1/palette", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (items) {
        pal.items = items;
        pal.at = Date.now();
        paletteRender();
      }).catch(function () { pal.items = pal.items || []; paletteRender(); });
    }
  }
  on("click", "[data-action=palette]", function (e) { e.preventDefault(); paletteOpen(); });
  on("input", "#palette-q", function () { pal.sel = 0; paletteRender(); });
  on("click", ".palette-item", function (e, row) { paletteRun(pal.shown[Number(row.dataset.index)]); });
  on("keydown", "#palette-q", function (e) {
    if (e.key === "ArrowDown") { e.preventDefault(); pal.sel = Math.min(pal.sel + 1, pal.shown.length - 1); paletteRender(); }
    else if (e.key === "ArrowUp") { e.preventDefault(); pal.sel = Math.max(pal.sel - 1, 0); paletteRender(); }
    else if (e.key === "Enter") { e.preventDefault(); paletteRun(pal.shown[pal.sel]); }
  });

  /* ---------- Keyboard shortcuts ---------- */
  var goKeys = { o: "/", l: "/labs", p: "/problems", a: "/approvals", k: "/ask", j: "/jobs", c: "/console", s: "/settings/ai", m: "/mcp", d: "/doctor" };
  var pendingG = 0;
  document.addEventListener("keydown", function (e) {
    var t = e.target;
    var typing = t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName));
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); paletteOpen(); return; }
    if (typing || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === "?") { var h = $("#shortcuts-dialog"); if (h) h.showModal(); return; }
    if (e.key === "/") {
      var s = $("[data-search]");
      if (s) { e.preventDefault(); s.focus(); }
      return;
    }
    if (e.key === "g") { pendingG = Date.now(); return; }
    if (pendingG && Date.now() - pendingG < 1200 && goKeys[e.key]) { pendingG = 0; window.location.href = goKeys[e.key]; }
  });

  /* ---------- YAML editor ---------- */
  function esc(s) { return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"); }
  function highlightYAML(src) {
    return src.split("\n").map(function (line) {
      var m = line.match(/^(\s*)(#.*)$/);
      if (m) return esc(m[1]) + '<span class="y-com">' + esc(m[2]) + "</span>";
      var out = "";
      var km = line.match(/^(\s*-?\s*)([^\s#"'][^:#]*?|"[^"]*"|'[^']*')(:)(\s|$)(.*)$/);
      var rest = line;
      if (km) {
        out += esc(km[1]) + '<span class="y-key">' + esc(km[2]) + '</span><span class="y-punct">:</span>' + esc(km[4]);
        rest = km[5];
      } else {
        var dm = line.match(/^(\s*-\s*)(.*)$/);
        if (dm) { out += esc(dm[1]); rest = dm[2]; }
        else { var lead = line.match(/^\s*/)[0]; out += esc(lead); rest = line.slice(lead.length); }
      }
      var cm = rest.match(/^(.*?)(\s+#.*)$/);
      var value = cm ? cm[1] : rest;
      var comment = cm ? cm[2] : "";
      var v = value.trim();
      var cls = "";
      if (/^(true|false|yes|no|on|off|null|~)$/i.test(v)) cls = "y-bool";
      else if (/^-?\d+(\.\d+)?([eE][-+]?\d+)?$/.test(v)) cls = "y-num";
      else if (/^["']/.test(v)) cls = "y-str";
      out += cls ? '<span class="' + cls + '">' + esc(value) + "</span>" : esc(value);
      if (comment) out += '<span class="y-com">' + esc(comment) + "</span>";
      return out;
    }).join("\n");
  }
  function initEditor(ed) {
    if (ed._init) return;
    ed._init = true;
    var ta = $("textarea", ed);
    var code = $("pre code", ed);
    var gutter = $(".gutter", ed);
    var errLines = {};
    function render() {
      code.innerHTML = highlightYAML(ta.value) + "\n";
      var n = ta.value.split("\n").length;
      if (gutter.children.length !== n) {
        gutter.textContent = "";
        for (var i = 1; i <= n; i++) gutter.appendChild(el("div", null, String(i)));
      }
      $$("div", gutter).forEach(function (d, i) { d.classList.toggle("err", !!errLines[i + 1]); });
      sync();
    }
    function sync() {
      code.parentElement.scrollTop = ta.scrollTop;
      code.parentElement.scrollLeft = ta.scrollLeft;
      gutter.scrollTop = ta.scrollTop;
    }
    ta.addEventListener("input", render);
    ta.addEventListener("scroll", sync);
    ta.addEventListener("keydown", function (e) {
      if (e.key === "Tab") {
        e.preventDefault();
        var s = ta.selectionStart, end = ta.selectionEnd, v = ta.value;
        if (e.shiftKey) {
          var ls = v.lastIndexOf("\n", s - 1) + 1;
          if (v.substr(ls, 2) === "  ") {
            ta.value = v.slice(0, ls) + v.slice(ls + 2);
            ta.selectionStart = ta.selectionEnd = Math.max(ls, s - 2);
          }
        } else {
          ta.value = v.slice(0, s) + "  " + v.slice(end);
          ta.selectionStart = ta.selectionEnd = s + 2;
        }
        render();
        ta.dispatchEvent(new Event("input", { bubbles: true }));
      } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "s") {
        e.preventDefault();
        var form = ta.form;
        var save = form && $("[data-editor-save]", form);
        if (save) save.click(); else if (form) form.requestSubmit();
      } else if (e.key === "Enter" && !e.shiftKey) {
        // Keep the indentation of the current line.
        var p = ta.selectionStart, val = ta.value;
        var lineStart = val.lastIndexOf("\n", p - 1) + 1;
        var indent = val.slice(lineStart, p).match(/^\s*/)[0];
        if (/:\s*$/.test(val.slice(lineStart, p))) indent += "  ";
        if (indent) {
          e.preventDefault();
          ta.value = val.slice(0, p) + "\n" + indent + val.slice(ta.selectionEnd);
          ta.selectionStart = ta.selectionEnd = p + 1 + indent.length;
          render();
          ta.dispatchEvent(new Event("input", { bubbles: true }));
        }
      }
    });
    ed._setErrors = function (lines) {
      errLines = {};
      (lines || []).forEach(function (l) { errLines[l] = true; });
      render();
    };
    ed._saved = ta.value;
    ta.addEventListener("input", function () { markDirty(ed); });
    render();
  }
  function initEditors(scope) { $$("[data-editor]", scope).forEach(initEditor); }

  /* Unsaved edits light up the Save button, and leaving the page asks
     first. A save in flight counts as saved, so the refresh that follows a
     successful save doesn't ask; a failed save is unsaved again. */
  function markDirty(ed) {
    var ta = $("textarea", ed);
    var dirty = !ed._saving && ta.value !== ed._saved;
    ed.classList.toggle("dirty", dirty);
    var save = ta.form && $("[data-editor-save]", ta.form);
    if (save) save.classList.toggle("unsaved", dirty);
  }
  window.addEventListener("beforeunload", function (e) {
    if ($$("[data-editor].dirty").length) { e.preventDefault(); e.returnValue = ""; }
  });
  document.body.addEventListener("htmx:beforeRequest", function (e) {
    var form = e.detail.elt;
    if (!form || form.tagName !== "FORM") return;
    $$("[data-editor]", form).forEach(function (ed) { ed._saving = true; markDirty(ed); });
  });
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var form = e.detail.elt;
    if (!form || form.tagName !== "FORM") return;
    $$("[data-editor]", form).forEach(function (ed) {
      if (!ed._saving) return;
      ed._saving = false;
      if (e.detail.successful) ed._saved = $("textarea", ed).value;
      markDirty(ed);
    });
  });
  document.body.addEventListener("htmx:afterSettle", function (e) {
    initEditors(e.target);
    var status = e.target.closest ? e.target.closest("[data-editor-status]") : null;
    var marker = status ? $("[data-error-lines]", status) || status : null;
    if (marker) {
      var ed = $(status.dataset.editorStatus);
      var lines = (marker.getAttribute("data-error-lines") || "").split(",").filter(Boolean).map(Number);
      if (ed && ed._setErrors) ed._setErrors(lines);
    }
  });

  /* ---------- Console ---------- */
  var cons = { tree: null, hist: [], pos: -1 };
  try { cons.hist = JSON.parse(store("hangar.console.history") || "[]"); } catch (e) { cons.hist = []; }
  function loadTree() {
    if (cons.tree) return;
    fetch("/api/v1/commands", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (t) { cons.tree = t; }).catch(function () { cons.tree = []; });
  }
  function suggestions(value) {
    if (!cons.tree) return [];
    var words = value.trim().split(/\s+/).filter(Boolean);
    if (words[0] === "hangar") words.shift();
    var endsWithSpace = /\s$/.test(value);
    var partial = endsWithSpace ? "" : (words.pop() || "");
    var path = words.filter(function (w) { return w[0] !== "-"; }).join(" ");
    var out = [];
    cons.tree.forEach(function (c) {
      var parts = c.path.split(" ");
      var parent = parts.slice(0, -1).join(" ");
      if (parent === path && parts[parts.length - 1].indexOf(partial) === 0 && !partial.startsWith("-")) out.push({ value: parts[parts.length - 1], tip: c.short });
      if (c.path === path && partial.startsWith("-")) {
        (c.flags || []).forEach(function (f) { if (("--" + f.name).indexOf(partial) === 0) out.push({ value: "--" + f.name, tip: f.usage }); });
      }
    });
    return out.slice(0, 12);
  }
  function renderSuggest(form) {
    var box = $(".console-suggest", form.parentElement);
    var input = $("input[name=cmd]", form);
    if (!box || !input) return;
    box.textContent = "";
    suggestions(input.value).forEach(function (s) {
      var b = el("button", null, s.value);
      b.type = "button";
      b.title = s.tip || "";
      b.addEventListener("click", function () {
        var v = input.value.replace(/\S*$/, "");
        input.value = v + s.value + " ";
        input.focus();
        renderSuggest(form);
      });
      box.appendChild(b);
    });
  }
  on("focusin", "[data-console] input[name=cmd]", function () { loadTree(); });
  on("input", "[data-console] input[name=cmd]", function (e, input) { renderSuggest(input.form); });
  on("keydown", "[data-console] input[name=cmd]", function (e, input) {
    if (e.key === "ArrowUp" && cons.hist.length) {
      e.preventDefault();
      cons.pos = Math.min(cons.pos + 1, cons.hist.length - 1);
      input.value = cons.hist[cons.hist.length - 1 - cons.pos];
    } else if (e.key === "ArrowDown") {
      e.preventDefault();
      cons.pos = Math.max(cons.pos - 1, -1);
      input.value = cons.pos < 0 ? "" : cons.hist[cons.hist.length - 1 - cons.pos];
    } else if (e.key === "Tab") {
      var s = suggestions(input.value);
      if (s.length) {
        e.preventDefault();
        input.value = input.value.replace(/\S*$/, "") + s[0].value + " ";
        renderSuggest(input.form);
      }
    } else if (e.key === "c" && e.ctrlKey) {
      var stop = $$("[data-console] [data-cancel-run]").pop();
      if (stop) { e.preventDefault(); stop.click(); }
    } else if (e.key === "l" && e.ctrlKey) {
      e.preventDefault();
      var log = $("[data-console] .term");
      if (log) log.textContent = "";
    }
  });
  document.body.addEventListener("htmx:beforeRequest", function (e) {
    var form = e.target.closest && e.target.closest("[data-console] form");
    if (!form) return;
    var input = $("input[name=cmd]", form);
    var v = input.value.trim();
    if (v && cons.hist[cons.hist.length - 1] !== v) {
      cons.hist.push(v);
      cons.hist = cons.hist.slice(-200);
      store("hangar.console.history", JSON.stringify(cons.hist));
    }
    cons.pos = -1;
  });
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var form = e.target.closest && e.target.closest("[data-console] form");
    if (form && e.detail.successful) {
      var input = $("input[name=cmd]", form);
      var stdin = $("input[name=stdin]", form);
      input.value = "";
      if (stdin) stdin.value = "";
      renderSuggest(form);
    }
  });
  // A finished run has nothing left to stop.
  document.body.addEventListener("htmx:sseClose", function (e) {
    var run = e.target;
    if (!run.classList || !run.classList.contains("run")) return;
    run.classList.add("finished");
    var stop = $("[data-cancel-run]", run);
    if (stop) stop.remove();
  });

  /* ---------- Chat ---------- */
  on("keydown", "[data-chat] textarea", function (e, ta) {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (ta.value.trim()) ta.form.requestSubmit();
    }
  });
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var form = e.target.closest && e.target.closest("[data-chat] form");
    if (form && e.detail.successful) {
      var ta = $("textarea", form);
      if (ta) ta.value = "";
    }
  });

  /* ---------- Init ---------- */
  function init(scope) {
    refreshTimes(scope);
    autoscroll(scope);
    initEditors(scope);
    openDialogs(scope);
  }
  document.body.addEventListener("htmx:afterSettle", function (e) { autoscroll(e.target); });
  init(document);
  setTheme(root.dataset.theme || "dark");
  connectLive();
})();
