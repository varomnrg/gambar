// gambar dashboard: drag-and-drop and paste upload, copy buttons, selection with bulk actions,
// confirmations, the phone menu and filter auto-submit. No framework.
(function () {
  "use strict";
  var toastTimer;
  function toast(text) {
    var t = document.getElementById("toast");
    if (!t) return;
    document.getElementById("toast-text").textContent = text;
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { t.hidden = true; }, 2600);
  }

  function upload(files) {
    var list = Array.prototype.filter.call(files, function (f) { return /^image\//.test(f.type) || f.type === ""; });
    if (!list.length) return;
    var fd = new FormData();
    var album = new URLSearchParams(location.search).get("album");
    if (album) fd.append("album", album);
    list.forEach(function (f) { fd.append("file", f, f.name || "pasted.png"); });
    toast("Uploading " + list.length + (list.length === 1 ? " image…" : " images…"));
    fetch("/upload", { method: "POST", body: fd, credentials: "same-origin" })
      .then(function (r) { return r.json(); })
      .then(function (res) {
        var ok = (res.images || []).filter(function (i) { return !i.error; });
        var bad = (res.images || []).filter(function (i) { return i.error; });
        if (ok.length === 1 && !bad.length && navigator.clipboard) {
          navigator.clipboard.writeText(ok[0].url).catch(function () {});
          toast("Uploaded. Link copied.");
        } else {
          toast(ok.length + " uploaded" + (bad.length ? ", " + bad.length + " refused (" + bad[0].error.replace(/_/g, " ") + ")" : ""));
        }
        setTimeout(function () { location.reload(); }, 900);
      })
      .catch(function () { toast("Upload failed. Check the connection."); });
  }

  document.addEventListener("DOMContentLoaded", function () {
    var input = document.getElementById("upload-input");
    if (input) input.addEventListener("change", function () { upload(input.files); input.value = ""; });

    var drop = document.getElementById("drop"), depth = 0;
    document.addEventListener("dragenter", function (e) {
      if (!e.dataTransfer || Array.prototype.indexOf.call(e.dataTransfer.types, "Files") < 0) return;
      depth++; if (drop) drop.hidden = false;
    });
    document.addEventListener("dragleave", function () { if (--depth <= 0) { depth = 0; if (drop) drop.hidden = true; } });
    document.addEventListener("dragover", function (e) { e.preventDefault(); });
    document.addEventListener("drop", function (e) {
      e.preventDefault(); depth = 0; if (drop) drop.hidden = true;
      if (e.dataTransfer && e.dataTransfer.files.length) upload(e.dataTransfer.files);
    });
    document.addEventListener("paste", function (e) {
      var t = e.target;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA")) return;
      var files = [];
      Array.prototype.forEach.call((e.clipboardData && e.clipboardData.items) || [], function (it) {
        if (it.kind === "file") { var f = it.getAsFile(); if (f) files.push(f); }
      });
      if (files.length) { e.preventDefault(); upload(files); }
    });

    document.querySelectorAll("[data-copy]").forEach(function (b) {
      b.addEventListener("click", function () {
        navigator.clipboard.writeText(b.dataset.copy).then(function () {
          b.dataset.copied = "true";
          toast("Copied");
          setTimeout(function () { delete b.dataset.copied; }, 1600);
        });
      });
    });

    document.querySelectorAll("form").forEach(function (f) {
      var bar = f.querySelector("[data-bulkbar]");
      if (!bar) return;
      var count = bar.querySelector("[data-selcount]");
      function sync() {
        var n = f.querySelectorAll('input[name="code"]:checked').length;
        bar.hidden = n === 0; if (count) count.textContent = n;
      }
      f.addEventListener("change", sync); sync();
    });

    document.addEventListener("submit", function (e) {
      var msg = e.target.getAttribute("data-confirm");
      var btn = e.submitter;
      if (btn && btn.getAttribute("data-confirm")) msg = btn.getAttribute("data-confirm");
      if (msg && !confirm(msg)) e.preventDefault();
    }, true);

    document.querySelectorAll("[data-autosubmit]").forEach(function (s) {
      s.addEventListener("change", function () { s.form.submit(); });
    });

    document.querySelectorAll("[data-date-toggle]").forEach(function (sel) {
      var date = document.getElementById(sel.dataset.dateToggle);
      sel.addEventListener("change", function () {
        date.hidden = sel.value !== "date";
        date.name = sel.value === "date" ? "expires" : "";
        sel.name = sel.value === "date" ? "" : "expires";
      });
    });

    var menu = document.querySelector("[data-menu]"), side = document.getElementById("side");
    if (menu && side) menu.addEventListener("click", function () { side.dataset.open = side.dataset.open === "true" ? "false" : "true"; });
  });
})();
