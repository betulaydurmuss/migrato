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
    migration: { render: migrationPage, nav: "ladder" },
    history: { render: historyPage },
    lint: { render: lintPage },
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

  /* ---------- SQL ---------- */
  const KEYWORDS = new Set(("ADD ALTER ALWAYS AND AS ASC BETWEEN BIGINT BY CASCADE CHECK COLUMN COMMENT CONCURRENTLY CONSTRAINT CREATE DATA DEFAULT DELETE DESC DROP EXISTS FOREIGN FROM FUNCTION GENERATED IDENTITY IF IN INDEX INSERT INTEGER INTO IS KEY NOT NULL ON ONLY OR PRIMARY REFERENCES RENAME SELECT SET TABLE TEXT TIMESTAMPTZ TO TYPE UNIQUE UPDATE USING VALID VALIDATE VALUES WHERE WITH").split(" "));
  // tokens cuts SQL into [class, text] pairs: c comment, s string, k keyword.
  function tokens(sql) {
    const out = [];
    let i = 0;
    while (i < sql.length) {
      const rest = sql.slice(i);
      let m;
      if (rest.startsWith("--")) {
        const e = rest.indexOf("\n");
        m = ["c", e < 0 ? rest : rest.slice(0, e)];
      } else if (rest.startsWith("/*")) {
        const e = rest.indexOf("*/");
        m = ["c", e < 0 ? rest : rest.slice(0, e + 2)];
      } else if (rest[0] === "'") {
        let j = 1;
        while (j < rest.length && !(rest[j] === "'" && rest[j + 1] !== "'")) j += rest[j] === "'" ? 2 : 1;
        m = ["s", rest.slice(0, j + 1)];
      } else if ((m = /^\$[A-Za-z_]*\$/.exec(rest))) {
        const tag = m[0];
        const e = rest.indexOf(tag, tag.length);
        m = ["s", e < 0 ? rest : rest.slice(0, e + tag.length)];
      } else if ((m = /^[A-Za-z_][A-Za-z0-9_]*/.exec(rest))) {
        m = [KEYWORDS.has(m[0].toUpperCase()) ? "k" : "", m[0]];
      } else {
        m = ["", rest[0]];
      }
      out.push(m);
      i += m[1].length;
    }
    return out;
  }
  // sqlBlock renders numbered lines starting at first, with findings
  // shown under the line they point at.
  function sqlBlock(sql, first, findings) {
    const lines = [[]];
    for (const [cls, text] of tokens(sql.replace(/\s+$/, ""))) {
      text.split("\n").forEach((part, i) => {
        if (i > 0) lines.push([]);
        if (part) lines[lines.length - 1].push(cls ? `<span class="${cls}">${esc(part)}</span>` : esc(part));
      });
    }
    const at = {};
    for (const f of findings || []) (at[f.line] = at[f.line] || []).push(f);
    return `<pre class="sql">${lines.map((l, i) => {
      const n = first + i;
      const fs = at[n] || [];
      const worst = fs.some((f) => f.severity === "error") ? " error" : "";
      return `<div class="ln${fs.length ? " flag" + worst : ""}"><span class="no">${n}</span><span class="tx">${l.join("")}</span></div>` +
        fs.map(findingHTML).join("");
    }).join("")}</pre>`;
  }
  function findingHTML(f) {
    return `<div class="finding ${esc(f.severity)}"><b>${esc(f.severity)}</b> · ${esc(f.message)} <span class="muted">(${esc(f.rule)})</span><p>${esc(f.advice)}</p></div>`;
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

  /* ---------- one migration ---------- */
  async function migrationPage(seq, version) {
    let d;
    try {
      d = await api("/api/migrations/" + encodeURIComponent(version));
    } catch (e) {
      if (seq === state.seq) pageEl.innerHTML = `<h1>Migration ${esc(version)}</h1><p class="empty">${esc(e.message)}</p>`;
      return;
    }
    if (seq !== state.seq) return;
    const stateText = { applied: "applied", pending: "pending", changed: "applied, but the file was edited since", missing: "applied, but the file is gone" }[d.state] || d.state;
    const rec = d.record;
    let html = `<p class="muted"><a href="#/">Migrations</a> /</p>
      <div class="head"><span class="v">${pad(d.version)}</span><h1>${esc(d.name.replace(/_/g, " "))}</h1></div>
      <dl class="meta">
        <dt>state</dt><dd>${esc(stateText)}${rec ? ` · ${esc(date(rec.at))} by ${esc(rec.by)} on ${esc(rec.host)}, took ${esc(took(rec.took_ms))}` : ""}</dd>
        ${d.file_name ? `<dt>file</dt><dd class="mono">${esc(d.file_name)}</dd>` : ""}
        ${d.file_name ? `<dt>runs</dt><dd>${d.no_transaction ? "statement by statement, without a transaction" : "in one transaction, with its history row"}</dd>` : ""}
        ${d.checksum ? `<dt>checksum</dt><dd class="mono">${esc(d.checksum.slice(0, 16))}${d.state === "changed" ? ` <span class="tag changed">recorded ${esc(rec.checksum.slice(0, 16))}</span>` : ""}</dd>` : ""}
      </dl>`;
    let main = "";
    if (d.up) {
      main += `<h2>Up · ${plural(d.statements.length, "statement")}</h2>` + sqlBlock(d.up, d.up_line, d.findings_list);
      const fileLevel = d.findings_list.filter((f) => !f.sql);
      if (fileLevel.length) main += fileLevel.map(findingHTML).join("");
      main += `<h2>Down</h2>` + (d.reversible ? sqlBlock(d.down, d.down_line, []) : `<p class="muted">No down section: this migration cannot be rolled back.</p>`);
    } else {
      main += `<p class="empty">There is no file for this migration any more; only its history is left.</p>`;
    }
    const side = `<h2>History</h2>` + (d.records.length
      ? `<ul class="records">${d.records.slice().reverse().map((r) => `<li><span class="d ${esc(r.direction)}">${r.direction === "up" ? "applied" : "rolled back"}</span> ${esc(date(r.at))} ${esc(clock(r.at))}<br><span class="muted">${esc(r.by)} on ${esc(r.host)} · ${esc(took(r.took_ms))}</span></li>`).join("")}</ul>`
      : `<p class="muted">Never applied.</p>`);
    pageEl.innerHTML = html + `<div class="cols"><div>${main}</div><aside class="side">${side}</aside></div>`;
  }

  /* ---------- history ---------- */
  async function historyPage(seq) {
    const rows = await api("/api/history");
    if (seq !== state.seq) return;
    if (!rows.length) {
      pageEl.innerHTML = `<h1>History</h1><p class="empty">Nothing has been applied yet.</p>`;
      return;
    }
    let html = `<h1>History</h1><p class="lede">Every migration applied or rolled back, newest first. Rows are only ever added.</p>`;
    let day = "";
    let open = false;
    for (const r of rows) {
      const d = date(r.at);
      if (d !== day) {
        if (open) html += `</table>`;
        html += `<p class="day">${esc(d)}</p><table class="rows">`;
        day = d;
        open = true;
      }
      html += `<tr><td class="t">${esc(clock(r.at))}</td><td class="dir ${esc(r.direction)}">${r.direction === "up" ? "up" : "down"}</td>
        <td><a href="#/m/${r.version}"><span class="mono muted">${pad(r.version)}</span> ${esc(r.name.replace(/_/g, " "))}</a></td>
        <td class="took">${esc(took(r.took_ms))}</td><td class="by">${esc(r.by)} <span class="muted">on ${esc(r.host)}</span></td></tr>`;
    }
    pageEl.innerHTML = html + `</table>`;
  }

  /* ---------- lint ---------- */
  async function lintPage(seq) {
    const l = await api("/api/lint");
    if (seq !== state.seq) return;
    const byFile = new Map();
    for (const f of l.findings) {
      if (!byFile.has(f.file)) byFile.set(f.file, []);
      byFile.get(f.file).push(f);
    }
    const count = (sev) => l.findings.filter((f) => f.severity === sev).length;
    let html = `<h1>Lint</h1><p class="lede">Statements that are quick on a laptop and hurt on a busy table. <b>${plural(count("error"), "error")}</b>, <b>${plural(count("warning"), "warning")}</b>, ${plural(count("notice"), "notice")}.</p>`;
    if (!byFile.size) html += `<p class="empty">Nothing to say about any file.</p>`;
    for (const [file, fs] of byFile) {
      html += `<div class="lintfile"><h3><a href="#/m/${fs[0].version}"><span class="mono">${esc(file)}</span></a></h3>${fs.map((f) => `<div class="finding ${esc(f.severity)}"><b>line ${f.line}</b> · ${esc(f.message)} <span class="muted">(${esc(f.rule)})</span>${f.sql ? `<p class="mono">${esc(f.sql)}</p>` : ""}<p>${esc(f.advice)}</p></div>`).join("")}</div>`;
    }
    const off = new Set(l.disabled || []);
    html += `<h2>Rules</h2><table class="rules">${l.rules.map((r) => `<tr class="${off.has(r.name) ? "off" : ""}"><td>${esc(r.name)}</td><td class="sev"><span class="tag ${esc(r.severity)}">${esc(r.severity)}</span></td><td>${esc(r.summary)}</td></tr>`).join("")}</table>
      <p class="muted">Silence a rule for one statement with <code>-- migrato:ignore rule-name</code> on the line above it.</p>`;
    pageEl.innerHTML = html;
  }

  /* ---------- runs ---------- */
  async function startRun(action, steps) {
    const name = ($("#by") && $("#by").value.trim()) || by();
    if (!name) {
      toast("Say who you are first: the history records it.", true);
      $("#by") && $("#by").focus();
      return;
    }
    setBy(name);
    const what = action === "up" ? (steps === 1 ? "apply the next migration" : "apply every pending migration") : "roll back the newest migration";
    if (!confirm(`This will ${what} on\n${state.meta.target}\n\nGo ahead?`)) return;
    try {
      state.run = await api("/api/run", "POST", { action, steps, by: name });
      drawRun();
      render();
    } catch (e) {
      toast(e.message, true);
    }
  }

  function drawRun() {
    const el = $("#run");
    const r = state.run;
    if (!r) {
      el.hidden = true;
      return;
    }
    const evs = r.events || [];
    const lines = [];
    let total = 0;
    let finished = 0;
    for (const e of evs) {
      if (e.kind === "start") total++;
      if (e.kind === "done") finished++;
    }
    evs.forEach((e, i) => {
      const t = `<span class="t">${esc(clock(e.at))}</span>`;
      const now = i === evs.length - 1 && !r.finished ? "now" : "";
      if (e.kind === "locked") lines.push(`<li>${t}<span>lock taken</span></li>`);
      if (e.kind === "statement") lines.push(`<li class="${now}">${t}<span>${pad(e.version)} ${esc(e.direction)} · ${e.of > 1 ? `statement ${e.index} of ${e.of}, line ${e.line}: ` : ""}${esc(e.sql)}</span></li>`);
      if (e.kind === "done") lines.push(`<li class="done">${t}<span>${pad(e.version)} ${esc(e.name)} ${esc(e.direction)} in ${esc(took(e.took_ms))}</span></li>`);
      if (e.kind === "failed") lines.push(`<li class="failed">${t}<span>${pad(e.version)} ${esc(e.name)} failed</span></li>`);
      if (e.kind === "released") lines.push(`<li>${t}<span>lock released</span></li>`);
    });
    const label = r.action === "up" ? "Applying" : r.action === "down" ? "Rolling back" : "Redoing";
    const status = r.finished ? (r.error ? "failed" : "finished") : "running";
    const pct = r.finished ? 100 : total ? Math.round((100 * finished) / Math.max(total, 1)) : 4;
    el.innerHTML = `<div class="in"><div class="title"><b>${esc(label)}</b><span class="muted">started by ${esc(r.by)} at ${esc(clock(r.started))} · ${status}</span>
      ${r.finished ? `<button class="btn x" id="closeRun">Close</button>` : ""}</div>
      <div class="bar"><i data-w="${pct}"></i></div>
      <ol>${lines.join("")}</ol>${r.error ? `<p class="err">${esc(r.error)}</p>` : ""}</div>`;
    el.querySelector(".bar i").style.width = pct + "%";
    const list = el.querySelector("ol");
    list.scrollTop = list.scrollHeight;
    const close = $("#closeRun");
    if (close) close.addEventListener("click", () => { state.run = null; drawRun(); });
    el.hidden = false;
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

  /* ---------- live ---------- */
  function listen() {
    const es = new EventSource("/api/stream" + (token ? "?token=" + encodeURIComponent(token) : ""));
    es.addEventListener("run", (ev) => {
      const e = JSON.parse(ev.data);
      if (!state.run || state.run.finished) state.run = { action: "up", by: "someone", started: e.at, events: [] };
      state.run.events.push(e);
      drawRun();
    });
    es.addEventListener("finished", (ev) => {
      state.run = JSON.parse(ev.data);
      drawRun();
      if (state.run.error) toast("The run failed; see the sheet below.", true);
      soon();
    });
    es.addEventListener("changed", soon);
  }

  async function start() {
    try {
      state.meta = await api("/api/meta");
    } catch (e) {
      pageEl.innerHTML = `<p class="empty">${esc(e.message)}. If the panel was started with a token, open the link it printed.</p>`;
      return;
    }
    $("#where").textContent = state.meta.mode === "demo" ? "demo · in memory" : state.meta.dir;
    $("#foot").textContent = `migrato ${state.meta.version} · ${state.meta.can_apply ? "this panel can run migrations" : "this panel only looks; start it with -allow-apply to run migrations from here"}`;
    try {
      const r = await api("/api/run");
      if (r && !r.finished) {
        state.run = r;
        drawRun();
      }
    } catch (e) { /* no run */ }
    window.addEventListener("hashchange", render);
    render();
    listen();
  }

  start();
})();
