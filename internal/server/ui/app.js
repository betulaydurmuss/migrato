/* migrato panel: the ladder of migrations with the database's place on
   it, one migration's SQL with lint notes, the history, lint, and the
   sheet that follows a run. */
(function () {
  "use strict";

  const $ = (s, r) => (r || document).querySelector(s);
  const esc = (s) => String(s == null ? "" : s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const pageEl = $("#page");

  const PAGES = {
    ladder: { render: ladderPage },
  };

  const state = { meta: null, route: null, seq: 0, run: null };

  /* ---------- token and API ---------- */
  const params = new URLSearchParams(location.search);
  let token = "";
  try {
    if (params.get("token")) sessionStorage.setItem("migrato-token", params.get("token"));
    token = sessionStorage.getItem("migrato-token") || "";
  } catch (e) {
    token = params.get("token") || "";
  }

  async function api(path, method, body) {
    const headers = {};
    if (token) headers.Authorization = "Bearer " + token;
    if (method && method !== "GET") headers["X-Migrato-Action"] = "1";
    if (body) headers["Content-Type"] = "application/json";
    const res = await fetch(path, { method: method || "GET", headers, body: body ? JSON.stringify(body) : undefined });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error((data && data.error) || res.status + " " + res.statusText);
    return data;
  }

  /* ---------- helpers ---------- */
  let toastTimer = null;
  function toast(msg, bad) {
    const t = $("#toast");
    t.textContent = msg;
    t.className = "toast" + (bad ? " bad" : "");
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { t.hidden = true; }, 4000);
  }
  const pad = (v) => String(v).padStart(4, "0");
  function ago(iso) {
    const s = (Date.now() - Date.parse(iso)) / 1000;
    if (s < 90) return "just now";
    if (s < 3600) return Math.round(s / 60) + " min ago";
    if (s < 86400) return Math.round(s / 3600) + " h ago";
    const d = Math.round(s / 86400);
    return d === 1 ? "yesterday" : d + " days ago";
  }
  const date = (iso) => new Date(iso).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric" });
  const clock = (iso) => new Date(iso).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
  function took(ms) {
    if (ms < 1) return "<1 ms";
    if (ms < 1000) return ms + " ms";
    if (ms < 60000) return (ms / 1000).toFixed(1) + " s";
    return Math.floor(ms / 60000) + " min " + Math.round((ms % 60000) / 1000) + " s";
  }
  const plural = (n, one, many) => n + " " + (n === 1 ? one : many || one + "s");
  function by() {
    try { return localStorage.getItem("migrato-by") || ""; } catch (e) { return ""; }
  }
  function setBy(v) {
    try { localStorage.setItem("migrato-by", v); } catch (e) { /* private mode */ }
  }

  /* ---------- the ladder ---------- */
  async function ladderPage(seq) {
    const st = await api("/api/status");
    if (seq !== state.seq) return;
    const can = state.meta && state.meta.can_apply;
    const running = state.run && !state.run.finished;
    const pending = st.rows.filter((r) => r.state === "pending");
    const problems = st.problems || [];
    let html = `<h1>Migrations</h1><p class="lede">${esc(state.meta.target)}</p>
      <div class="summary">
        <div class="hot"><b>${st.current ? pad(st.current) : "none"}</b><span>database is at</span></div>
        <div><b>${st.applied}</b><span>applied</span></div>
        <div><b>${pending.length}</b><span>pending</span></div>
        <div><b>${problems.length}</b><span>${problems.length === 1 ? "problem" : "problems"}</span></div>
        <div><span class="lock${st.holder ? " held" : ""}">${st.holder ? "locked by pid " + esc(st.holder.pid) + (st.holder.app ? " (" + esc(st.holder.app) + ")" : "") : "lock free"}</span></div>
      </div>`;
    if (st.files_error) html += `<div class="note bad"><p><b>The migration files do not read:</b></p><p class="mono">${esc(st.files_error)}</p></div>`;
    if (problems.length) {
      html += `<div class="note"><p><b>${plural(problems.length, "problem")} between the files and the database</b></p>${problems.map((p) => `<p>${esc(p.message)}</p>`).join("")}</div>`;
    }
    if (!st.rows.length) {
      pageEl.innerHTML = html + `<p class="empty">No migrations yet. Create one with <code>migrato new create_users</code>.</p>`;
      return;
    }
    const step = (r) => {
      const tags = [];
      if (r.state === "changed") tags.push(`<span class="tag changed">edited since applied</span>`);
      if (r.state === "missing") tags.push(`<span class="tag missing">file gone</span>`);
      if (r.out_of_turn) tags.push(`<span class="tag warning">out of turn</span>`);
      if (r.no_transaction) tags.push(`<span class="tag">no transaction</span>`);
      if (r.state !== "missing" && !r.reversible) tags.push(`<span class="tag">one way</span>`);
      for (const sev of ["error", "warning"]) {
        const n = (r.counts || {})[sev];
        if (n) tags.push(`<span class="tag ${sev}">${plural(n, sev)}</span>`);
      }
      const right = r.record
        ? `<b>${esc(r.record.by)}</b> · ${esc(ago(r.record.at))}`
        : "pending";
      return `<li class="step ${esc(r.state)}"><span class="v">${pad(r.version)}</span>
        <span class="n"><a href="#/m/${r.version}">${esc(r.name.replace(/_/g, " "))}</a><span class="tags">${tags.join("")}</span></span>
        <span class="r">${right}</span></li>`;
    };
    const above = st.rows.filter((r) => r.state !== "pending" || r.version < st.current);
    const below = st.rows.filter((r) => r.state === "pending" && r.version > st.current);
    let acts = "";
    if (can) {
      const dis = running ? " disabled" : "";
      acts = `<span class="acts">
        ${below.length ? `<button class="btn main" data-run="up" data-steps="1"${dis}>Apply ${pad(below[0].version)}</button>` : ""}
        ${below.length > 1 ? `<button class="btn main" data-run="up" data-steps="0"${dis}>Apply all ${below.length}</button>` : ""}
        ${st.current ? `<button class="btn" data-run="down" data-steps="1"${dis}>Roll back ${pad(st.current)}</button>` : ""}
        <label class="who">as <input id="by" maxlength="64" placeholder="your name" value="${esc(by())}"></label></span>`;
    }
    const here = `<li class="here"><span class="label">database is here</span><span class="line"></span>${acts}</li>`;
    html += `<ol class="ladder">${above.map(step).join("")}${here}${below.map(step).join("")}</ol>`;
    pageEl.innerHTML = html;
    const byEl = $("#by");
    if (byEl) byEl.addEventListener("change", () => setBy(byEl.value.trim()));
    pageEl.querySelectorAll("[data-run]").forEach((b) => b.addEventListener("click", () => startRun(b.dataset.run, Number(b.dataset.steps))));
  }

  /* ---------- router ---------- */
  function route() {
    const h = location.hash.replace(/^#\/?/, "");
    const [head, arg] = h.split("/");
    if (head === "m" && arg) return { page: "migration", arg: decodeURIComponent(arg) };
    if (PAGES[head]) return { page: head };
    return { page: "ladder" };
  }

  async function render() {
    const r = route();
    state.route = r;
    const seq = ++state.seq;
    const p = PAGES[r.page];
    document.querySelectorAll(".nav a").forEach((a) => a.classList.toggle("on", a.dataset.page === (p.nav || r.page)));
    try {
      await p.render(seq, r.arg);
    } catch (e) {
      if (seq === state.seq) pageEl.innerHTML = `<p class="empty">Could not load: ${esc(e.message)}</p>`;
    }
  }

  let again = null;
  function soon() {
    clearTimeout(again);
    again = setTimeout(render, 250);
  }


  async function start() {
    try {
      state.meta = await api("/api/meta");
    } catch (e) {
      pageEl.innerHTML = `<p class="empty">${esc(e.message)}. If the panel was started with a token, open the link it printed.</p>`;
      return;
    }
    $("#where").textContent = state.meta.mode === "demo" ? "demo · in memory" : state.meta.dir;
    $("#foot").textContent = `migrato ${state.meta.version}`;
    window.addEventListener("hashchange", render);
    render();
  }

  start();
})();
