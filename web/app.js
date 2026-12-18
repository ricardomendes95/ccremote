"use strict";
(() => {
  const $ = (s) => document.querySelector(s);
  const views = { login: $("#v-login"), list: $("#v-list"), session: $("#v-session") };
  const KEYS = {
    esc: "\x1b", ctrlc: "\x03", stab: "\x1b[Z", tab: "\t", up: "\x1b[A", down: "\x1b[B",
    left: "\x1b[D", right: "\x1b[C", enter: "\r", bs: "\x7f", 1: "1", 2: "2", 3: "3",
  };
  const STATE_LABEL = { working: "trabalhando", idle: "parada", ended: "encerrada" };

  let listTimer = null;
  let sess = null; // sessão aberta

  function show(name) {
    for (const [k, el] of Object.entries(views)) el.hidden = k !== name;
  }

  async function api(path, opts = {}) {
    const r = await fetch(path, { credentials: "same-origin", ...opts,
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) } });
    if (r.status === 401 && !path.startsWith("/api/login")) { route("login"); throw new Error("401"); }
    return r;
  }

  function ago(ms) {
    const s = Math.max(0, Math.round((Date.now() - ms) / 1000));
    if (s < 5) return "agora";
    if (s < 60) return `há ${s}s`;
    const m = Math.round(s / 60);
    if (m < 60) return `há ${m} min`;
    const h = Math.round(m / 60);
    return h < 24 ? `há ${h} h` : `há ${Math.round(h / 24)} d`;
  }
  const base = (p) => (p || "").split("/").filter(Boolean).pop() || p || "";
  const shortPath = (p) => (p || "").replace(/^\/home\/[^/]+/, "~");

  // ---------- roteamento ----------
  async function boot() {
    let me;
    try { me = await (await fetch("/api/me", { credentials: "same-origin" })).json(); }
    catch { setTimeout(boot, 2000); return; }
    if (!me.auth) {
      $("#login-notice").hidden = me.configured;
      route("login");
      return;
    }
    onHash();
  }

  function route(name, id) {
    stopList();
    closeSession();
    if (name === "login") { show("login"); return; }
    if (name === "session" && id) { openSession(id); return; }
    show("list");
    startList();
  }

  function onHash() {
    const m = location.hash.match(/^#\/s\/([0-9a-f]+)$/);
    if (m) route("session", m[1]); else route("list");
  }
  window.addEventListener("hashchange", onHash);

  // ---------- login ----------
  $("#login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const f = new FormData(e.target);
    const err = $("#login-error");
    err.textContent = "";
    const btn = e.target.querySelector("button");
    btn.disabled = true;
    try {
      const r = await fetch("/api/login", { method: "POST", credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username: f.get("username"), password: f.get("password") }) });
      const j = await r.json().catch(() => ({}));
      if (r.ok) { e.target.reset(); location.hash = ""; onHash(); return; }
      if (r.status === 429) err.textContent = `Muitas tentativas. Tente de novo em ${Math.ceil((j.retry_after || 60) / 60)} min.`;
      else err.textContent = j.error || "Não deu para entrar.";
    } catch { err.textContent = "Sem conexão com o PC."; }
    finally { btn.disabled = false; }
  });

  $("#btn-logout").addEventListener("click", async () => {
    await fetch("/api/logout", { method: "POST", credentials: "same-origin" });
    route("login");
  });

  // ---------- lista ----------
  function startList() {
    refreshList();
    listTimer = setInterval(refreshList, 2000);
  }
  function stopList() { clearInterval(listTimer); listTimer = null; }

  async function refreshList() {
    let list;
    try {
      const r = await api("/api/sessions");
      list = await r.json();
      $("#list-status").textContent = "";
    } catch (e) {
      if (e.message !== "401") $("#list-status").textContent = "sem conexão…";
      return;
    }
    const root = $("#session-list");
    root.textContent = "";
    $("#list-empty").hidden = list.length > 0;
    const groups = new Map();
    for (const s of list) {
      if (!groups.has(s.account)) groups.set(s.account, []);
      groups.get(s.account).push(s);
    }
    for (const [acc, items] of [...groups].sort((a, b) => a[0].localeCompare(b[0]))) {
      const g = document.createElement("div");
      g.className = "group";
      g.textContent = acc;
      const n = document.createElement("span");
      n.className = "n";
      n.textContent = items.filter((s) => s.state !== "ended").length;
      g.append(n);
      root.append(g);
      for (const s of items) {
        const b = document.createElement("button");
        b.className = "card" + (s.state === "ended" ? " ended" : "");
        const dot = document.createElement("span");
        dot.className = "dot " + s.state;
        const t = document.createElement("span");
        t.className = "t";
        t.textContent = cleanTitle(s.title) || base(s.cwd);
        const when = document.createElement("span");
        when.className = "when";
        when.textContent = s.state === "working" ? STATE_LABEL.working : `${STATE_LABEL[s.state]} · ${ago(s.last_output)}`;
        const p = document.createElement("span");
        p.className = "p";
        const cmd = base((s.cmd || [])[0] || "");
        p.textContent = shortPath(s.cwd) + (cmd && cmd !== "claude" ? ` · ${cmd}` : "");
        b.append(dot, t, when, p);
        b.addEventListener("click", () => { location.hash = `#/s/${s.id}`; });
        root.append(b);
      }
    }
  }

  // O claude escreve um caractere de status no título (✳, spinner braille…).
  const cleanTitle = (t) => (t || "").replace(/^[⠀-⣿✳✻✽✶✢·*⏺\s]+/, "").trim();

  // ---------- sessão ----------
  const term = new Terminal({
    fontFamily: 'ui-monospace, "Cascadia Mono", "SF Mono", Menlo, Consolas, monospace',
    fontSize: 12, scrollback: 5000, cursorBlink: false, allowProposedApi: false,
    theme: { background: "#0f0e0d", foreground: "#f0ece4", cursor: "#d97757", selectionBackground: "#5a4030" },
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  let termOpened = false;
  term.onData((d) => sess && sess.send({ type: "keys", data: d }));

  const zoomKey = "ccr.zoom";
  let zoom = parseFloat(localStorage.getItem(zoomKey) || "0"); // 0 = automático

  function autoFont(cols) {
    const w = $("#term-wrap").clientWidth - 10;
    return Math.max(6, Math.min(14, Math.floor((w / (cols * 0.602)) * 10) / 10));
  }
  function applyFont() {
    if (!sess) return;
    const fs = sess.remote ? (zoom || 13) : (zoom || autoFont(sess.cols));
    if (term.options.fontSize !== fs) term.options.fontSize = fs;
  }

  function phoneSize() {
    const wrap = $("#term-wrap"), el = $("#term");
    el.style.width = wrap.clientWidth - 8 + "px";
    el.style.height = wrap.clientHeight - 8 + "px";
    const d = fit.proposeDimensions();
    el.style.width = el.style.height = "";
    return d && d.cols ? { cols: Math.max(20, d.cols), rows: Math.max(8, d.rows) } : null;
  }

  function openSession(id) {
    show("session");
    if (!termOpened) { term.open($("#term")); termOpened = true; }
    term.reset();
    $("#s-title").textContent = "…";
    $("#s-sub").textContent = "";
    $("#s-ended").hidden = true;
    views.session.classList.remove("off");
    sess = { id, ws: null, cols: 80, rows: 24, remote: false, closed: false, retry: 0, send: () => {} };
    connect(sess);
    api("/api/sessions").then((r) => r.json()).then((list) => {
      const s = list.find((x) => x.id === id);
      if (!s) { $("#s-title").textContent = "Sessão não encontrada"; return; }
      if (sess && sess.id === id) {
        sess.info = s;
        $("#s-title").textContent = cleanTitle(s.title) || base(s.cwd);
        $("#s-sub").textContent = `${s.account} · ${shortPath(s.cwd)}`;
      }
    }).catch(() => {});
  }

  function connect(s) {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    const ws = new WebSocket(`${proto}://${location.host}/ws/sessions/${s.id}`);
    ws.binaryType = "arraybuffer";
    s.ws = ws;
    s.fresh = true;
    s.send = (m) => { if (ws.readyState === 1) ws.send(JSON.stringify(m)); };
    setConn("off");
    ws.onopen = () => { s.retry = 0; setConn("on"); };
    ws.onmessage = (ev) => {
      if (typeof ev.data === "string") { onMeta(s, JSON.parse(ev.data)); return; }
      if (s.fresh) { term.reset(); s.fresh = false; }
      term.write(new Uint8Array(ev.data));
    };
    ws.onclose = () => {
      setConn("err");
      if (s.closed || sess !== s) return;
      s.retry = Math.min(s.retry + 1, 6);
      setTimeout(() => { if (!s.closed && sess === s) connect(s); }, 500 * 2 ** (s.retry - 1));
    };
  }

  function onMeta(s, m) {
    if (m.type !== "meta") return;
    s.cols = m.cols; s.rows = m.rows; s.remote = m.remote_size;
    $("#btn-fit").setAttribute("aria-pressed", String(!!m.remote_size));
    applyFont();
    if (m.cols && m.rows && (term.cols !== m.cols || term.rows !== m.rows)) term.resize(m.cols, m.rows);
    if (m.title) $("#s-title").textContent = cleanTitle(m.title) || $("#s-title").textContent;
    const ended = m.state === "ended";
    $("#s-ended").hidden = !ended;
    views.session.classList.toggle("off", ended);
    if (ended) $("#s-ended").textContent = m.exit_code ? `Sessão encerrada (código ${m.exit_code}).` : "Sessão encerrada.";
  }

  function setConn(c) { $("#s-conn").className = "dot " + c; }

  function closeSession() {
    if (!sess) return;
    sess.closed = true;
    if (sess.ws) sess.ws.close();
    sess = null;
  }

  $("#btn-back").addEventListener("click", () => { location.hash = ""; });
  $("#btn-redraw").addEventListener("click", () => sess && sess.send({ type: "redraw" }));
  $("#btn-fit").addEventListener("click", () => {
    if (!sess) return;
    if (sess.remote) { sess.send({ type: "resize", cols: 0, rows: 0 }); return; }
    term.options.fontSize = zoom || 13;
    const d = phoneSize();
    if (d) sess.send({ type: "resize", cols: d.cols, rows: d.rows });
  });
  function setZoom(delta) {
    const cur = term.options.fontSize;
    zoom = Math.max(6, Math.min(24, Math.round((cur + delta) * 10) / 10));
    localStorage.setItem(zoomKey, String(zoom));
    applyFont();
    if (sess && sess.remote) { const d = phoneSize(); if (d) sess.send({ type: "resize", ...d }); }
  }
  $("#btn-zoom-in").addEventListener("click", () => setZoom(+1));
  $("#btn-zoom-out").addEventListener("click", () => setZoom(-1));
  // toque longo em A− volta ao automático
  $("#btn-zoom-out").addEventListener("contextmenu", (e) => { e.preventDefault(); zoom = 0; localStorage.removeItem(zoomKey); applyFont(); });

  window.addEventListener("resize", () => {
    if (!sess) return;
    applyFont();
    if (sess.remote) {
      clearTimeout(sess.rt);
      sess.rt = setTimeout(() => { const d = phoneSize(); if (d && sess) sess.send({ type: "resize", ...d }); }, 300);
    }
  });

  $("#keys").addEventListener("click", (e) => {
    const k = e.target.closest("button")?.dataset.k;
    if (k && sess) sess.send({ type: "keys", data: KEYS[k] });
  });
  // não roubar o foco do campo de texto ao tocar nas teclas
  $("#keys").addEventListener("mousedown", (e) => e.preventDefault());

  const msg = $("#msg");
  const grow = () => { msg.style.height = "auto"; msg.style.height = Math.min(msg.scrollHeight, innerHeight * 0.4) + "px"; };
  msg.addEventListener("input", grow);
  msg.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); $("#composer").requestSubmit(); }
  });
  $("#composer").addEventListener("submit", (e) => {
    e.preventDefault();
    if (!sess) return;
    const text = msg.value;
    sess.send({ type: "text", data: text, submit: true });
    msg.value = "";
    grow();
  });

  if ("serviceWorker" in navigator && window.isSecureContext) {
    navigator.serviceWorker.register("sw.js").catch(() => {});
  }
  boot();
})();
