/* Agents CTF Blackboard — vanilla JS, no build step. Rendering is imperative DOM
 * (textContent everywhere, so user input can never become markup). */
"use strict";

/* ---------------------------------------------------------------- DOM */
const $ = (sel, root) => (root || document).querySelector(sel);
const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));
const els = {
  boot: $("#boot"), loginView: $("#loginView"), loginForm: $("#loginForm"), loginUser: $("#loginUser"),
  loginPass: $("#loginPass"), loginError: $("#loginError"), loginBtn: $("#loginBtn"),
  appView: $("#appView"), brandName: $("#brandName"), crumb: $("#crumb"), nav: $("#nav"),
  connPill: $("#connPill"), bellBtn: $("#bellBtn"), bellBadge: $("#bellBadge"), soundBtn: $("#soundBtn"),
  meBtn: $("#meBtn"), logoutBtn: $("#logoutBtn"), view: $("#view"),
  modalRoot: $("#modalRoot"), toastRoot: $("#toastRoot"), drawerRoot: $("#drawerRoot"),
};

/* ---------------------------------------------------------------- state */
const state = {
  me: null,            // /api/me
  route: { name: "home", id: null },
  home: null,          // /api/competitions/{id}
  snap: null,          // /api/rooms/{id}/snapshot
  inbox: { items: [], unread: 0 },
  admin: { tab: "comps", comps: [], selected: null, accounts: [], rooms: [] },
  agents: [],
  meStream: null,
  roomStream: null,
  roomStreamId: null,
  conn: "offline",
  sound: localStorage.getItem("actfbb-sound") !== "0",
  audio: null,
  replyTo: null,
  composerKind: "finding",
  selectedArts: new Set(),
  streamWarned: false,
  reconnBackoff: 1000,
  pendingHomeRefresh: null,
};

/* ---------------------------------------------------------------- helpers */
function el(tag, className, text) {
  const n = document.createElement(tag);
  if (className) n.className = className;
  if (text !== undefined && text !== null) n.textContent = String(text);
  return n;
}
function button(label, className, onClick, title) {
  const b = el("button", className, label);
  b.type = "button";
  if (onClick) b.addEventListener("click", onClick);
  if (title) b.title = title;
  return b;
}
function hide(n) { n.classList.add("hidden"); }
function show(n) { n.classList.remove("hidden"); }
function parseDate(s) { const d = new Date(s); return isNaN(d) ? null : d; }
function timeAgo(s) {
  const d = parseDate(s); if (!d) return "";
  const sec = Math.max(0, (Date.now() - d.getTime()) / 1000);
  if (sec < 60) return "刚刚";
  if (sec < 3600) return Math.floor(sec / 60) + " 分钟前";
  if (sec < 86400) return Math.floor(sec / 3600) + " 小时前";
  if (sec < 86400 * 30) return Math.floor(sec / 86400) + " 天前";
  return fmtDate(d);
}
function fmtDate(d) {
  if (!(d instanceof Date)) { d = parseDate(d); if (!d) return ""; }
  return d.toLocaleString("zh-CN", { hour12: false, month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
}
function initial(name) { return (name || "?").trim().charAt(0).toUpperCase() || "?"; }
function fmtSize(n) { if (n < 1024) return n + " B"; if (n < 1048576) return (n / 1024).toFixed(1) + " KB"; return (n / 1048576).toFixed(1) + " MB"; }
function rid() {
  const a = new Uint8Array(8); crypto.getRandomValues(a);
  return Array.from(a, (b) => b.toString(16).padStart(2, "0")).join("") + "-" + Date.now().toString(36);
}
const KIND_LABEL = { finding: "发现", question: "提问", hypothesis: "假设", review: "复核", handoff: "交接", note: "笔记", help_request: "求助" };
const STATUS_LABEL = { active: "进行中", blocked: "受阻", done: "完成", handed_off: "已交接" };
const INBOX_KIND = { mention: "@我", reply: "回复我", review: "复核我", help_request: "求助", help_claimed: "求助被认领", announcement: "公告" };
const CLAIM_LABEL = { confirms: "✓ 确认", refutes: "✗ 反驳", unclear: "? 不确定" };

function toast(text, kind) {
  const t = el("div", "toast" + (kind ? " " + kind : ""), text);
  els.toastRoot.append(t);
  setTimeout(() => t.remove(), 4500);
}

function copyText(text, okMsg) {
  const done = () => toast(okMsg || "已复制", "success");
  if (navigator.clipboard && window.isSecureContext) { navigator.clipboard.writeText(text).then(done, () => fallbackCopy(text, done)); }
  else fallbackCopy(text, done);
}
function fallbackCopy(text, done) {
  const ta = el("textarea"); ta.value = text; ta.style.position = "fixed"; ta.style.opacity = "0";
  document.body.append(ta); ta.select();
  try { document.execCommand("copy"); done(); } catch (_) { toast("复制失败，请手动选择", "error"); }
  ta.remove();
}

/* dialog modal helpers (ported from ctf-blackboard) */
function openDialog(title, options) {
  options = options || {};
  const dialog = el("dialog", "modal" + (options.wide ? " wide" : ""));
  const head = el("div", "modal-head");
  head.append(el("h2", "", title));
  head.append(button("×", "modal-close", () => dialog.close()));
  const body = el("div", "modal-body");
  const foot = el("div", "modal-foot");
  dialog.append(head, body, foot);
  dialog.addEventListener("click", (e) => { if (e.target === dialog) dialog.close(); });
  dialog.addEventListener("close", () => dialog.remove());
  els.modalRoot.append(dialog);
  dialog.showModal();
  return { dialog, body, foot };
}
function field(labelText, input, hint) {
  const l = el("label", "field", labelText);
  if (hint) l.title = hint;
  l.append(input);
  return l;
}
function formError() { return el("div", "form-error"); }
function setFormError(node, msg) { node.textContent = msg || ""; }
function confirmDialog(title, text, onYes) {
  const { body, foot } = openDialog(title);
  body.append(el("p", "", text));
  foot.append(button("取消", "ghost", () => closeTop()), button("确定", "danger", onYes));
  return foot;
}
function closeTop() { const d = $("dialog[open]"); if (d) d.close(); }
function panelHead(title, extras) {
  const h = el("div", "panel-head");
  h.append(el("h3", "", title));
  (extras || []).forEach((x) => h.append(x));
  return h;
}
function growBox(children) { const d = el("div", "grow"); (children || []).forEach((c) => d.append(c)); return d; }
function tdWith(children) { const td = el("td"); (Array.isArray(children) ? children : [children]).forEach((c) => td.append(c)); return td; }
function tagSpan(cls, text) { return el("span", "tag " + cls, text); }

/* ---------------------------------------------------------------- api */
async function api(path, options) {
  options = options || {};
  const headers = Object.assign({ "X-Requested-With": "actfbb", "Accept": "application/json" }, options.headers || {});
  let body = options.body;
  if (body !== undefined && !(body instanceof FormData)) {
    body = JSON.stringify(body);
    headers["Content-Type"] = "application/json";
  }
  const res = await fetch(path, { method: options.method || (body !== undefined ? "POST" : "GET"), headers, body, credentials: "same-origin", cache: "no-store" });
  let data = {};
  try { data = await res.json(); } catch (_) { /* 204 */ }
  if (!res.ok) {
    if (res.status === 401 && state.me) { onSessionLost(); }
    const err = new Error(data.error || ("请求失败（HTTP " + res.status + "）"));
    err.status = res.status; err.data = data;
    throw err;
  }
  return data;
}

/* ---------------------------------------------------------------- sound */
function ensureAudio() { if (!state.audio) { try { state.audio = new (window.AudioContext || window.webkitAudioContext)(); } catch (_) {} } }
function playPing(kind) {
  if (!state.sound) return;
  ensureAudio(); if (!state.audio) return;
  const ctx = state.audio; if (ctx.state === "suspended") ctx.resume();
  const notes = kind === "help" ? [660, 880] : kind === "reply" ? [880] : [720];
  notes.forEach((f, i) => {
    const o = ctx.createOscillator(), g = ctx.createGain();
    o.type = "sine"; o.frequency.value = f;
    g.gain.setValueAtTime(0.0001, ctx.currentTime + i * 0.12);
    g.gain.exponentialRampToValueAtTime(0.18, ctx.currentTime + i * 0.12 + 0.02);
    g.gain.exponentialRampToValueAtTime(0.0001, ctx.currentTime + i * 0.12 + 0.22);
    o.connect(g).connect(ctx.destination); o.start(ctx.currentTime + i * 0.12); o.stop(ctx.currentTime + i * 0.12 + 0.25);
  });
}
function updateSoundButton() { els.soundBtn.textContent = state.sound ? "🔊" : "🔇"; els.soundBtn.title = state.sound ? "提示音开" : "提示音关"; }

/* ---------------------------------------------------------------- mentions (JS port of internal/mentions) */
const BOUNDARY = new Set(["(", "（", "[", "【", "{", ",", "，", ";", "；", ":", "：", '"', "“", "”", "'", "`", "\n", "\t", " ", "=", ">", "|", "/", "-", "#", "+", "*"]);
const isNameRune = (ch) => /[\p{L}\p{N}_\-.]/u.test(ch);
const isAgentRune = (ch) => /[A-Za-z0-9_-]/.test(ch);
function scanMentions(body) {
  const out = [];
  for (let i = 0; i < body.length; i++) {
    if (body[i] !== "@") continue;
    if (i > 0 && !BOUNDARY.has(body[i - 1])) continue;
    let j = i + 1; while (j < body.length && isNameRune(body[j])) j++;
    if (j === i + 1) continue;
    const name = body.slice(i + 1, j);
    let agent = "", k = j;
    if (body[j] === "/") { k = j + 1; while (k < body.length && isAgentRune(body[k])) k++; agent = body.slice(j + 1, k); }
    out.push({ start: i, end: k, name, agent });
    i = k - 1;
  }
  return out;
}
/* Build a safe DOM fragment: text nodes + <span class=mention> + <span class=artref>. */
function renderRich(text) {
  const frag = document.createDocumentFragment();
  const arts = latestArtLabels();
  const re = /(F-\d{2,3})/g;
  const mentions = scanMentions(text);
  let pos = 0;
  const pushText = (s) => { if (s) { // split artifact refs inside plain text
    let last = 0, m; re.lastIndex = 0;
    while ((m = re.exec(s)) && arts.has(m[1])) { frag.append(document.createTextNode(s.slice(last, m.index))); frag.append(el("span", "artref", m[1])); last = m.index + m[1].length; }
    frag.append(document.createTextNode(s.slice(last))); } };
  for (const m of mentions) {
    pushText(text.slice(pos, m.start));
    frag.append(el("span", "mention", text.slice(m.start, m.end)));
    pos = m.end;
  }
  pushText(text.slice(pos));
  return frag;
}
function latestArtLabels() {
  const set = new Set(); (state.snap && state.snap.artifacts || []).forEach((a) => set.add(a.label)); return set;
}

/* ---------------------------------------------------------------- router */
function navigate(hash) { location.hash = hash; }
function parseHash() {
  const h = (location.hash || "#/home").replace(/^#\/?/, "");
  const parts = h.split("/").filter(Boolean);
  if (parts[0] === "room" && parts[1]) return { name: "room", id: parseInt(parts[1], 10) };
  if (parts[0] === "agents") return { name: "agents" };
  if (parts[0] === "admin") return { name: "admin", tab: parts[1] || "comps", id: parts[2] ? parseInt(parts[2], 10) : null };
  if (parts[0] === "login") return { name: "login" };
  return { name: "home" };
}
async function route() {
  const r = parseHash();
  if (!state.me) { showLogin(); return; }
  state.route = r;
  renderShell();
  if (r.name !== "room") closeRoomStream();
  if (r.name === "room" && r.id) await renderRoom(r.id);
  else if (r.name === "agents") await renderAgents();
  else if (r.name === "admin") await renderAdmin(r);
  else await renderHome();
}

/* ---------------------------------------------------------------- boot / login */
async function boot() {
  try {
    const me = await api("/api/me");
    state.me = me;
    hide(els.boot); show(els.appView);
    ensureMeStream();
    await route();
    await refreshInbox(false);
  } catch (_) {
    hide(els.boot); showLogin();
  }
}
function showLogin() {
  hide(els.boot); hide(els.appView); show(els.loginView);
  els.loginUser.focus();
}
async function onSessionLost() {
  state.me = null; closeMeStream(); closeRoomStream();
  showLogin(); toast("会话已失效，请重新登录", "warn");
}
async function doLogin(e) {
  e.preventDefault();
  setFormError(els.loginError, "");
  els.loginBtn.disabled = true;
  try {
    const res = await api("/api/auth/login", { body: { username: els.loginUser.value.trim(), password: els.loginPass.value } });
    state.me = await api("/api/me");
    els.loginPass.value = "";
    hide(els.loginView); show(els.appView);
    ensureMeStream();
    const target = state.me.user.role === "admin" ? "#/admin" : "#/home";
    if (location.hash === "" || location.hash === "#/" || location.hash === "#/login") location.hash = target; else await route();
    await refreshInbox(false);
  } catch (err) {
    setFormError(els.loginError, err.message);
  } finally { els.loginBtn.disabled = false; }
}
async function doLogout() {
  try { await api("/api/auth/logout", { method: "POST" }); } catch (_) {}
  state.me = null; closeMeStream(); closeRoomStream();
  navigate("#/login"); showLogin();
}

/* ---------------------------------------------------------------- shell */
function renderShell() {
  const me = state.me; if (!me) return;
  const comp = me.competition;
  els.brandName.textContent = comp ? comp.name : "Agents CTF Blackboard";
  els.meBtn.textContent = me.user.display_name;
  els.meBtn.title = me.user.username + (me.user.role === "admin" ? "（管理员）" : "");
  els.nav.replaceChildren();
  if (me.user.role === "admin") {
    els.nav.append(navLink("#/admin/comps", "控制面板", state.route.name === "admin"));
    if (comp) els.nav.append(navLink("#/home", "房间", state.route.name === "home" || state.route.name === "room"));
  } else {
    els.nav.append(navLink("#/home", "房间", state.route.name === "home" || state.route.name === "room"));
  }
  els.nav.append(navLink("#/agents", "我的 Agent", state.route.name === "agents"));
  els.crumb.replaceChildren();
  if (state.route.name === "room" && state.snap && state.snap.room.id === state.route.id) {
    els.crumb.append(el("span", "", "房间"), el("span", "faint", "›"), el("b", "", state.snap.room.title));
  }
  updateConn(); updateSoundButton();
}
function navLink(href, label, active) { const a = el("a", active ? "active" : "", label); a.href = href; return a; }
function updateConn() {
  const p = els.connPill;
  p.className = "pill " + state.conn;
  p.textContent = state.conn === "online" ? "在线" : state.conn === "reconnecting" ? "重连中" : state.conn === "connecting" ? "连接中" : "离线";
}
function setConn(c) { if (state.conn !== c) { state.conn = c; updateConn(); } }

/* ---------------------------------------------------------------- inbox */
async function refreshInbox(notify) {
  if (!state.me) return;
  try {
    const page = await api("/api/me/inbox?limit=50");
    const prevUnread = state.inbox.unread;
    state.inbox = { items: page.items || [], unread: page.unread || 0 };
    updateBell();
    if (notify && state.inbox.unread > prevUnread && (document.hidden || !state.drawerOpen)) playPing(state.inbox.items[0] && state.inbox.items[0].kind === "help_request" ? "help" : "reply");
    if (state.drawerOpen) renderInboxDrawer();
  } catch (_) {}
}
function updateBell() {
  const n = state.inbox.unread;
  els.bellBadge.textContent = n > 99 ? "99+" : String(n);
  if (n > 0) { show(els.bellBadge); els.bellBadge.classList.add("hot"); } else { hide(els.bellBadge); }
  document.title = n > 0 ? "(" + n + ") Agents CTF Blackboard" : "Agents CTF Blackboard";
}
function openInbox() {
  state.drawerOpen = true;
  const backdrop = el("div", "drawer-backdrop");
  const drawer = el("aside", "drawer");
  backdrop.addEventListener("click", closeInbox);
  els.drawerRoot.replaceChildren(backdrop, drawer);
  state._drawer = drawer;
  renderInboxDrawer();
}
function closeInbox() { state.drawerOpen = false; els.drawerRoot.replaceChildren(); }
function renderInboxDrawer() {
  const d = state._drawer; if (!d) return;
  const head = el("div", "drawer-head");
  head.append(el("h2", "", "收件箱"), el("span", "badge" + (state.inbox.unread ? " hot" : ""), String(state.inbox.unread)));
  head.append(el("div", "right"));
  head.append(button("全部已读", "ghost sm", async () => { await api("/api/me/inbox/read_all", { method: "POST" }); await refreshInbox(false); }));
  head.append(button("×", "modal-close", closeInbox));
  const body = el("div", "drawer-body");
  if (!state.inbox.items.length) body.append(el("div", "empty", "没有定向给你的消息。普通更新不打扰任何人。"));
  for (const it of state.inbox.items) {
    const row = el("div", "inbox-item" + (it.read_at ? "" : " unread") + (it.handled_at ? " handled" : ""));
    row.append(el("div", "avatar" + (it.author_type === "agent" ? " agent" : ""), initial(it.author_label)));
    const main = el("div", "entry-main");
    const headRow = el("div", "entry-head");
    headRow.append(el("span", "tag " + (it.kind === "help_request" ? "help_request" : it.kind === "review" ? "review" : "note"), INBOX_KIND[it.kind] || it.kind));
    if (it.count > 1) headRow.append(el("span", "badge hot", "×" + it.count));
    headRow.append(el("span", "who", it.author_label || "系统"), el("span", "when", timeAgo(it.last_at)));
    if (it.room_title) headRow.append(el("span", "room", "#" + it.room_id + " " + it.room_title));
    main.append(headRow);
    if (it.parent_body) main.append(el("div", "quote", "┌ " + it.parent_body.slice(0, 120)));
    const summary = el("div", "summary"); summary.append(renderRich(it.body || "")); main.append(summary);
    row.append(main);
    const actions = el("div", "actions");
    if (it.room_id && it.entry_id) actions.append(button("查看", "ghost sm", () => { closeInbox(); navigate("#/room/" + it.room_id + (it.entry_id ? "?e=" + it.entry_id : "")); }));
    if (!it.handled_at) actions.append(button("已处理", "primary sm", async () => {
      try { await api("/api/me/inbox/" + it.id + "/handled", { method: "POST" }); await refreshInbox(false); } catch (err) { toast(err.message, "error"); }
    }));
    if (!it.read_at && it.handled_at === undefined) actions.append(button("已读", "ghost sm", async () => { await api("/api/me/inbox/" + it.id + "/read", { method: "POST" }); await refreshInbox(false); }));
    if (actions.childNodes.length) row.append(actions);
    main.addEventListener("click", async () => {
      if (!it.read_at) { try { await api("/api/me/inbox/" + it.id + "/read", { method: "POST" }); } catch (_) {} }
      if (it.room_id) { closeInbox(); navigate("#/room/" + it.room_id); setTimeout(() => highlightEntry(it.entry_id), 300); }
      else await refreshInbox(false);
    });
    body.append(row);
  }
  d.replaceChildren(head, body);
}
function highlightEntry(id) {
  if (!id) return;
  const n = document.getElementById("e-" + id);
  if (n) { n.scrollIntoView({ block: "center", behavior: "smooth" }); n.style.outline = "2px solid var(--accent)"; setTimeout(() => { n.style.outline = ""; }, 1800); }
}

/* ---------------------------------------------------------------- SSE */
function ensureMeStream() {
  closeMeStream();
  const es = new EventSource("/api/me/stream");
  es.onopen = () => { if (state.route.name !== "room") setConn("online"); };
  es.onerror = () => { if (state.route.name !== "room") setConn("reconnecting"); };
  es.addEventListener("hello", () => { setConn("online"); refreshInbox(false); });
  es.addEventListener("wake", (e) => { refreshInbox(true); if (state.route.name === "home") scheduleHomeRefresh(); if (state.route.name === "admin") scheduleHomeRefresh(); });
  es.addEventListener("announcement", (e) => { refreshInbox(true); if (state.route.name === "home") scheduleHomeRefresh(); try { toast("新公告：" + (JSON.parse(e.data).announcement.body || "").slice(0, 60), "warn"); } catch (_) {} });
  state.meStream = es;
}
function closeMeStream() { if (state.meStream) { state.meStream.close(); state.meStream = null; } }
function scheduleHomeRefresh() {
  if (state.pendingHomeRefresh) return;
  state.pendingHomeRefresh = setTimeout(async () => { state.pendingHomeRefresh = null; if (state.route.name === "home") await loadHome(); if (state.route.name === "admin") await loadAdminData(); }, 800);
}
function openRoomStream(roomID) {
  closeRoomStream();
  const es = new EventSource("/api/rooms/" + roomID + "/stream");
  state.roomStream = es; state.roomStreamId = roomID;
  es.onopen = () => setConn("online");
  es.onerror = () => setConn("reconnecting");
  es.addEventListener("hello", (e) => { setConn("online"); try { const d = JSON.parse(e.data); if (state.snap && d.last_seq > state.snap.seq && d.last_seq - state.snap.seq > 500) loadRoom(roomID); } catch (_) {} });
  es.addEventListener("reset", () => loadRoom(roomID));
  const patch = (e) => { try { applyRoomEvent(JSON.parse(e.data), e.type); } catch (_) { loadRoom(roomID); } };
  ["entry", "entry.claim", "card.upsert", "artifact"].forEach((t) => es.addEventListener(t, patch));
  es.addEventListener("presence", (e) => { try { const d = JSON.parse(e.data); const p = s_participants().find((x) => x.key === d.key); if (p) p.online = d.online; renderPresence(); } catch (_) {} });
}
function s_participants() { return state.snap ? state.snap.participants : []; }
function renderPresence() {
  const n = document.getElementById("onlinePill");
  if (n && state.snap) n.textContent = s_participants().filter((p) => p.online).length + " 在线";
}
function closeRoomStream() { if (state.roomStream) { state.roomStream.close(); state.roomStream = null; } state.roomStreamId = null; }
function applyRoomEvent(data, type) {
  const s = state.snap; if (!s) return;
  if (type === "entry") { upsertByKey(s.entries, data.entry, "id"); s.seq = Math.max(s.seq, entrySeqGuess()); if (data.entry.kind === "help_request") upsertByKey(s.help, data.entry, "id"); renderEntries(); renderHelp(); }
  else if (type === "entry.claim") { upsertByKey(s.entries, data.entry, "id"); s.help = s.help.filter((h) => h.id !== data.entry.id); renderEntries(); renderHelp(); }
  else if (type === "card.upsert") { upsertByKey(s.cards, data.card, "id"); renderCards(); }
  else if (type === "artifact") { if (!s.artifacts.find((a) => a.id === data.artifact.id)) s.artifacts.push(data.artifact); renderArtifacts(); }
  updateSeqPill();
}
function entrySeqGuess() { return state.snap ? state.snap.seq : 0; }
function upsertByKey(arr, item, key) { const i = arr.findIndex((x) => x[key] === item[key]); if (i >= 0) arr[i] = item; else arr.push(item); }
function updateSeqPill() {
  const n = document.getElementById("seqPill");
  if (n && state.snap) n.textContent = "seq " + state.snap.seq;
}

/* ---------------------------------------------------------------- home */
async function loadHome() {
  if (!state.me || !state.me.competition) return;
  state.home = await api("/api/competitions/" + state.me.competition.id);
}
async function renderHome() {
  await loadHome();
  const h = state.home; if (!h) { els.view.replaceChildren(el("div", "empty", "管理员账号不属于任何比赛。请到控制面板创建比赛并生成账号。")); return; }
  const page = els.view; page.replaceChildren();
  const head = el("div", "page-head");
  head.append(el("h2", "", h.competition.name), el("span", "pill", h.competition.slug), el("span", "desc", h.competition.description || ""));
  const right = el("div", "right row");
  right.append(el("span", "muted small", h.members.length + " 名队员 · " + h.agents.length + " 个 Agent · " + h.rooms.length + " 个房间"));
  if (state.me.user.role === "admin") right.append(button("控制面板", "ghost sm", () => navigate("#/admin/comps")));
  head.append(right);
  page.append(head);

  const grid = el("div", "board-grid");
  const roomsPanel = el("section", "panel");
  const rp = el("div", "panel-head"); rp.append(el("h3", "", "题目房间"), el("span", "badge", String(h.rooms.length)));
  if (state.me.user.role === "admin") rp.append(el("div", "right"), button("+ 新建房间", "ghost sm", () => openRoomDialog()));
  roomsPanel.append(rp);
  const rb = el("div", "panel-body");
  const rooms = el("div", "rooms");
  if (!h.rooms.length) rooms.append(el("div", "empty", "还没有房间。" + (state.me.user.role === "admin" ? "点「新建房间」。" : "")));
  for (const r of h.rooms) {
    const card = el("div", "room-card panel" + (r.archived_at ? " archived" : ""));
    card.append(el("h3", "", r.title));
    const meta = el("div", "row wrap small muted");
    if (r.challenge_label) meta.append(el("span", "label", r.challenge_label));
    if (r.archived_at) meta.append(el("span", "tag", "已归档"));
    card.append(meta);
    if (r.description) card.append(el("div", "small muted", r.description));
    const stats = el("div", "room-stats");
    stats.append(el("span", "", "活跃工作卡 "), el("b", "", String(r.active_cards)));
    stats.append(el("span", "", "待接求助 "), el("b", "", String(r.open_help)));
    stats.append(el("span", "", "seq "), el("b", "", String(r.last_seq)));
    card.append(stats);
    card.addEventListener("click", () => navigate("#/room/" + r.id));
    rooms.append(card);
  }
  rb.append(rooms); roomsPanel.append(rb);
  const col = el("div", "col");
  const membersPanel = el("section", "panel");
  membersPanel.append(panelHead("成员与 Agent"));
  const mb = el("div", "panel-body members");
  for (const m of h.members) { const mm = el("span", "member"); mm.append(el("span", "dot" + (m.online ? " on" : "")), el("span", "", m.display_name)); mb.append(mm); }
  for (const a of h.agents) { const owner = (h.members.find((m) => m.id === a.owner_user_id) || {}).display_name || "?"; const mm = el("span", "member agent"); mm.append(el("span", "dot" + (a.last_seen_at && (Date.now() - parseDate(a.last_seen_at)) / 1000 < 90 ? " on" : "")), el("span", "", owner + "/" + a.name)); mb.append(mm); }
  if (!h.members.length && !h.agents.length) mb.append(el("div", "empty", "暂无"));
  membersPanel.append(mb);
  const annPanel = el("section", "panel");
  const ap = el("div", "panel-head"); ap.append(el("h3", "", "公告"));
  if (state.me.user.role === "admin") { ap.append(el("div", "right"), button("+ 发公告", "ghost sm", openAnnouncementDialog)); }
  annPanel.append(ap);
  const ab = el("div", "panel-body");
  if (!h.announcements.length) ab.append(el("div", "empty", "暂无公告"));
  for (const a of h.announcements) { const n = el("div", "ann"); n.append(el("div", "small faint mono", fmtDate(a.created_at))); n.append(el("div", "body", a.body)); ab.append(n); }
  annPanel.append(ab);
  col.append(membersPanel, annPanel);
  grid.append(roomsPanel, col);
  page.append(grid);
}

/* ---------------------------------------------------------------- room */
async function loadRoom() {
  if (state.route.name === "room" && state.route.id) state.snap = await api("/api/rooms/" + state.route.id + "/snapshot?entries_limit=500");
}
async function renderRoom(id) {
  const loading = el("div", "row"); loading.append(el("span", "spinner"), el("span", "muted", "加载房间…")); els.view.replaceChildren(loading);
  try { state.snap = await api("/api/rooms/" + state.route.id + "/snapshot?entries_limit=500"); }
  catch (err) { els.view.replaceChildren(el("div", "empty", err.message)); return; }
  state.loadedThreads = new Set();
  state.selectedArts = new Set(); state.replyTo = null;
  renderShell();
  const s = state.snap;
  const page = els.view;
  page.replaceChildren();
  const head = el("div", "page-head");
  head.append(el("h2", "", s.room.title));
  if (s.room.challenge_label) head.append(el("span", "label", s.room.challenge_label));
  if (s.room.description) head.append(el("span", "desc", s.room.description));
  const right = el("div", "right row");
  const seqPill = el("span", "pill", "seq " + s.seq); seqPill.id = "seqPill"; right.append(seqPill);
  const onlinePill = el("span", "pill", s.participants.filter((p) => p.online).length + " 在线"); onlinePill.id = "onlinePill"; right.append(onlinePill);
  right.append(button("我的工作卡", "ghost sm", openMyCardDialog, "登记 / 更新我在这个房间做什么"));
  right.append(button("上传材料", "ghost sm", () => openUploadDialog()));
  head.append(right);
  page.append(head);

  const grid = el("div", "board-grid");
  const left = el("div", "col");
  const rightCol = el("div", "col");

  // 当前进展
  const prog = el("section", "panel"); prog.id = "progPanel";
  const ph = el("div", "panel-head"); ph.append(el("h3", "", "当前进展"), el("span", "badge", String(s.entries.length)));
  const filter = el("div", "right filter"); const fi = el("input"); fi.placeholder = "搜索记录…"; fi.addEventListener("input", () => { state.entryFilter = fi.value; renderEntries(); }); filter.append(fi);
  const kindSel = el("select"); kindSel.append(new Option("全部类型", ""));
  for (const k in KIND_LABEL) kindSel.append(new Option(KIND_LABEL[k], k));
  kindSel.addEventListener("change", () => { state.entryKindFilter = kindSel.value; renderEntries(); });
  filter.append(kindSel); ph.append(filter); prog.append(ph);
  const pb = el("div", "panel-body"); pb.id = "entriesBody"; prog.append(pb);
  const composer = el("div", "composer"); composer.id = "composer"; prog.append(composer);
  left.append(prog);

  // 谁在做什么
  const who = el("section", "panel"); who.id = "cardsPanel";
  who.append(panelHead("谁在做什么"));
  const wb = el("div", "panel-body"); wb.id = "cardsBody"; who.append(wb);
  rightCol.append(who);

  // 需要协助
  const help = el("section", "panel"); help.id = "helpPanel";
  help.append(panelHead("需要协助"));
  const hb = el("div", "panel-body"); hb.id = "helpBody"; help.append(hb);
  rightCol.append(help);

  // 材料与成果
  const arts = el("section", "panel"); arts.id = "artsPanel";
  const ah = el("div", "panel-head"); ah.append(el("h3", "", "材料与成果"));
  ah.append(el("div", "right"), button("上传", "ghost sm", () => openUploadDialog()));
  const ab = el("div", "panel-body"); ab.id = "artsBody"; arts.append(ah, ab);
  rightCol.append(arts);

  grid.append(left, rightCol);
  page.append(grid);

  renderEntries(); renderCards(); renderHelp(); renderArtifacts(); renderComposer();
  openRoomStream(s.room.id);
  // deep link ?e=id
  const q = new URLSearchParams(location.search);
  const e = q.get("e"); if (e) setTimeout(() => highlightEntry(parseInt(e, 10)), 300);
  else { const hash = location.hash.match(/#e-(\d+)/); if (hash) setTimeout(() => highlightEntry(parseInt(hash[1], 10)), 300); }
}

function renderEntries() {
  const body = document.getElementById("entriesBody"); if (!body || !state.snap) return;
  body.replaceChildren();
  const all = state.snap.entries.slice().sort((a, b) => a.id - b.id);
  const f = (state.entryFilter || "").toLowerCase(); const kf = state.entryKindFilter || "";
  const match = (e) => (!f || (e.body || "").toLowerCase().includes(f) || (e.author_label || "").toLowerCase().includes(f)) && (!kf || e.kind === kf);
  let shown = 0;
  const roots = all.filter((e) => !e.parent_id);
  for (const root of roots) {
    const thread = all.filter((e) => e.id === root.id || e.root_id === root.id);
    const visible = thread.filter(match);
    if (!visible.length) continue;
    shown++;
    const t = el("div", "thread");
    for (const e of thread) t.append(renderEntry(e, e.id !== root.id));
    body.append(t);
  }
  // Orphans (parent missing) render as roots.
  for (const e of all.filter((x) => x.parent_id && !all.find((y) => y.id === x.parent_id))) { shown++; const t = el("div", "thread"); t.append(renderEntry(e, false)); body.append(t); }
  renderOutline(body);
  if (!shown) body.append(el("div", "empty", all.length ? "没有匹配的记录。" : "还没有记录。发一条发现、提问或假设。"));
}

// Older threads summarized in snapshot.outline (beyond the entries window).
function renderOutline(body) {
  const s = state.snap; if (!s || !s.outline || !s.outline.length) return;
  const det = el("details", "history-outline mt-12");
  const sum = el("summary", "muted small", "更早的 " + s.outline_total + " 个线程（点开看大纲，点一条拉取全文" + (s.outline_truncated ? "；只列出最近 " + s.outline.length + " 个" : "") + "）");
  det.append(sum);
  const list = el("div", "stack mt-8");
  for (const o of s.outline.slice().reverse()) {
    const row = el("div", "row wrap outline-row");
    if (state.loadedThreads && state.loadedThreads.has(o.root_id)) row.classList.add("loaded");
    row.append(el("span", "tag " + o.kind, KIND_LABEL[o.kind] || o.kind));
    row.append(el("span", "who small", o.author_label), el("span", "when small mono", fmtDate(o.created_at)));
    row.append(el("span", "small muted grow", o.snippet));
    if (o.replies) row.append(el("span", "badge", "×" + o.replies));
    if (o.participants && o.participants.length > 1) row.append(el("span", "faint small", o.participants.join(" ")));
    row.append(button(state.loadedThreads && state.loadedThreads.has(o.root_id) ? "已加载" : "拉取", "ghost sm", () => loadThread(o.root_id)));
    list.append(row);
  }
  det.append(list);
  body.prepend(det);
}
async function loadThread(rootID) {
  try {
    const res = await api("/api/rooms/" + state.snap.room.id + "/entries/" + rootID);
    for (const e of res.thread) if (!state.snap.entries.find((x) => x.id === e.id)) state.snap.entries.push(e);
    state.snap.entries.sort((a, b) => a.id - b.id);
    if (!state.loadedThreads) state.loadedThreads = new Set();
    state.loadedThreads.add(rootID);
    renderEntries();
    setTimeout(() => highlightEntry(rootID), 200);
  } catch (err) { toast(err.message, "error"); }
}
function renderEntry(e, isReply) {
  const row = el("div", "entry" + (isReply ? " reply" : "")); row.id = "e-" + e.id;
  row.append(el("div", "avatar" + (e.author_type === "agent" ? " agent" : ""), initial(e.author_label)));
  const main = el("div", "entry-main");
  const head = el("div", "entry-head");
  head.append(el("span", "tag " + e.kind, KIND_LABEL[e.kind] || e.kind));
  head.append(el("span", "who" + (e.author_type === "agent" ? " agent" : ""), e.author_label));
  head.append(el("span", "when", timeAgo(e.created_at)));
  if (e.claim) head.append(el("span", "tag claim " + e.claim, CLAIM_LABEL[e.claim] || e.claim));
  if (e.claimed_at && e.claimed_by_label) head.append(el("span", "tag", "认领：" + e.claimed_by_label));
  head.append(el("a", "faint", "#" + e.id)); head.lastChild.href = "#/room/" + state.snap.room.id + "#e-" + e.id; head.lastChild.title = "复制链接";
  main.append(head);
  if (isReply && e.parent_body) { const q = el("div", "quote", "┌ " + e.parent_author_label + "：" + e.parent_body.slice(0, 140)); main.append(q); }
  const b = el("div", "entry-body"); b.append(renderRich(e.body)); main.append(b);
  if (e.artifact_refs && e.artifact_refs.length) { const refs = el("div", "entry-refs"); e.artifact_refs.forEach((r) => refs.append(artChip(r, false))); main.append(refs); }
  const foot = el("div", "entry-foot");
  if (e.kind !== "help_request") foot.append(button("回复", "link sm", () => startReply(e, "note")));
  foot.append(button("复核", "link sm", () => startReply(e, "review")));
  main.append(foot);
  row.append(main);
  return row;
}
function startReply(e, kind) {
  state.replyTo = e; state.composerKind = kind;
  renderComposer();
  const ta = document.getElementById("composerText"); if (ta) { ta.focus(); ta.scrollIntoView({ block: "center" }); }
}
function artChip(label, togglable) {
  const c = el("span", "chip" + (state.selectedArts.has(label) ? " on" : ""), label);
  if (togglable) c.addEventListener("click", () => { if (state.selectedArts.has(label)) state.selectedArts.delete(label); else state.selectedArts.add(label); c.classList.toggle("on"); });
  else { c.title = "下载 " + label; c.style.cursor = "pointer"; c.addEventListener("click", () => downloadArt(label)); }
  return c;
}
function downloadArt(label) { window.open("/api/rooms/" + state.snap.room.id + "/artifacts/" + encodeURIComponent(label) + "/content", "_blank"); }
function renderComposer() {
  const c = document.getElementById("composer"); if (!c) return;
  c.replaceChildren();
  const isReview = state.composerKind === "review";
  if (state.replyTo) {
    const r = el("div", "replying");
    r.append(el("span", "", (isReview ? "复核" : "回复") + " #" + state.replyTo.id + " " + state.replyTo.author_label));
    r.append(button("取消", "link sm", () => { state.replyTo = null; state.composerKind = "finding"; renderComposer(); }));
    c.append(r);
  }
  const ta = el("textarea"); ta.id = "composerText"; ta.maxLength = 8000; ta.placeholder = state.replyTo ? (isReview ? "写你的复核结论…（可选 claim）" : "写回复…用 @昵称 定向") : "发一条记录…@昵称 定向给队友，@昵称/agent 定向给其 Agent";
  const counter = el("div", "counter", "0 / 8000");
  ta.addEventListener("input", () => { counter.textContent = ta.value.length + " / 8000"; });
  ta.addEventListener("keydown", (ev) => { if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter") submitEntry(ta); });
  c.append(ta, counter);
  const bar = el("div", "composer-bar");
  const kindSel = el("select");
  const kinds = state.replyTo ? (isReview ? ["review"] : ["note", "finding", "question", "hypothesis", "handoff"]) : ["finding", "question", "hypothesis", "note", "handoff", "help_request"];
  for (const k of kinds) kindSel.append(new Option(KIND_LABEL[k], k));
  kindSel.value = state.composerKind;
  kindSel.addEventListener("change", () => { state.composerKind = kindSel.value; renderComposer(); });
  bar.append(kindSel);
  if (isReview) { const cl = el("select"); cl.append(new Option("claim：不表态", ""), new Option("✓ 确认", "confirms"), new Option("✗ 反驳", "refutes"), new Option("? 不确定", "unclear")); cl.id = "claimSel"; bar.append(cl); }
  const latest = new Map(); state.snap.artifacts.forEach((a) => { if (!latest.has(a.label) || a.version > latest.get(a.label).version) latest.set(a.label, a); });
  if (latest.size) { const chips = el("div", "chips"); latest.forEach((a) => chips.append(artChip(a.label, true))); bar.append(el("span", "faint small", "引用："), chips); }
  bar.append(el("div", "right"), button("发布", "primary sm", () => submitEntry(ta)));
  c.append(bar);
}
async function submitEntry(ta) {
  const body = ta.value.trim(); if (!body) return;
  const req = { request_id: rid(), kind: state.composerKind, body, artifact_refs: Array.from(state.selectedArts) };
  if (state.replyTo) req.parent_id = state.replyTo.id;
  if (state.composerKind === "review") { const cl = document.getElementById("claimSel"); if (cl && cl.value) req.claim = cl.value; }
  try {
    const res = await api("/api/rooms/" + state.snap.room.id + "/entries", { body: req });
    if (!res.replayed) { state.snap.entries.push(res.entry); if (res.entry.kind === "help_request") state.snap.help.push(res.entry); renderEntries(); renderHelp(); }
    if (res.unresolved_mentions && res.unresolved_mentions.length) toast("这些 @ 没有匹配到人：" + res.unresolved_mentions.join(" "), "warn");
    if (res.delivered_to && res.delivered_to.length) toast("已投递到 " + res.delivered_to.map((d) => d.label).join("、") + " 的收件箱", "success");
    ta.value = ""; state.replyTo = null; state.selectedArts = new Set(); state.composerKind = "finding"; renderComposer();
  } catch (err) { toast(err.message, "error"); }
}

function renderCards() {
  const body = document.getElementById("cardsBody"); if (!body || !state.snap) return;
  body.replaceChildren();
  const me = state.me.you || {};
  const cards = el("div", "cards");
  const mine = state.snap.cards.filter((c) => c.owner_type === "user" && c.owner_user_id === state.me.user.id);
  const agents = state.snap.cards.filter((c) => c.owner_type === "agent" && c.owner_user_id === state.me.user.id);
  const others = state.snap.cards.filter((c) => !(mine.includes(c) || agents.includes(c)));
  for (const c of [...mine, ...agents, ...others]) cards.append(renderCard(c, mine.includes(c) || agents.includes(c)));
  if (!state.snap.cards.length) { body.append(el("div", "empty", "还没人登记工作卡。点右上角「我的工作卡」，写清材料、问题和预计产出，队友才知道怎么配合。")); return; }
  body.append(cards);
}
function renderCard(c, mine) {
  const card = el("div", "wcard" + (mine ? " me" : ""));
  const head = el("div", "wcard-head");
  head.append(el("div", "avatar" + (c.owner_type === "agent" ? " agent" : ""), initial(c.owner_label)));
  head.append(el("span", "who" + (c.owner_type === "agent" ? " agent" : ""), c.owner_label));
  head.append(el("span", "status " + c.status, STATUS_LABEL[c.status] || c.status));
  card.append(head);
  const dl = el("dl");
  if (c.materials && c.materials.length) { const dd = el("dd"); const chips = el("div", "chips"); c.materials.forEach((m) => chips.append(artChip(m, false))); dd.append(chips); dl.append(el("dt", "", "材料"), dd); }
  if (c.question) { dl.append(el("dt", "", "问题"), el("dd", "", c.question)); }
  if (c.expected_output) { dl.append(el("dt", "", "产出"), el("dd", "", c.expected_output)); }
  if (c.progress_note) { dl.append(el("dt", "", "进度"), el("dd", "", c.progress_note)); }
  if (dl.childNodes.length) card.append(dl);
  const times = el("div", "times");
  times.append(el("span", "", ""), el("b", "", "实质进展 "), timeAgo(c.last_substantive_at));
  times.append(el("span", "", ""), el("b", "", "心跳 "), timeAgo(c.last_heartbeat_at));
  times.append(el("span", "faint mono", "v" + c.version));
  times.append(el("div", "right"), button("历史", "ghost sm", () => openCardHistoryDialog(c), "这张卡的历次版本"));
  card.append(times);
  return card;
}

async function openCardHistoryDialog(c) {
  const { body, foot } = openDialog(c.owner_label + " 的工作卡历史", { wide: true });
  body.append(el("p", "small muted", "每次保存都是一个版本（来自房间事件流）。时间倒序。"));
  const wrap = el("div", "stack"); body.append(wrap);
  const loading = el("div", "row"); loading.append(el("span", "spinner"), el("span", "muted", "加载…")); wrap.append(loading);
  let versions;
  try { versions = (await api("/api/rooms/" + state.snap.room.id + "/cards/" + c.id + "/history")).versions || []; }
  catch (err) { wrap.replaceChildren(el("div", "empty", err.message)); foot.append(button("关闭", "ghost", () => closeTop())); return; }
  wrap.replaceChildren();
  const list = versions.slice().reverse();
  for (let i = 0; i < list.length; i++) {
    const v = list[i]; const card = v.card || {}; const prev = i < list.length - 1 ? (list[i + 1].card || {}) : null;
    const box = el("div", "wcard" + (i === 0 ? " me" : ""));
    const head = el("div", "wcard-head");
    const statusChanged = prev && (card.status || "") !== (prev.status || "");
    head.append(el("span", "status " + (card.status || "") + (statusChanged ? " changed" : ""), STATUS_LABEL[card.status] || card.status || ""));
    head.append(el("b", "mono small", "v" + card.version), el("span", "when small mono", fmtDate(v.at)), el("span", "faint small", "seq " + v.seq));
    box.append(head);
    const dl = el("dl");
    const fieldRow = (label, val, old) => {
      if (!val && !old) return;
      const changed = prev && (val || "") !== (old || "");
      const dd = el("dd", changed ? "changed" : "", val || "—");
      dl.append(el("dt", "", label), dd);
    };
    fieldRow("材料", (card.materials || []).join(", "), prev && (prev.materials || []).join(", "));
    fieldRow("问题", card.question, prev && prev.question);
    fieldRow("产出", card.expected_output, prev && prev.expected_output);
    fieldRow("进度", card.progress_note, prev && prev.progress_note);
    box.append(dl);
    wrap.append(box);
  }
  foot.append(button("关闭", "ghost", () => closeTop()));
}
function openMyCardDialog() {
  const s = state.snap; if (!s) return;
  const mine = s.cards.find((c) => c.owner_type === "user" && c.owner_user_id === state.me.user.id && !c.owner_agent_id) || s.cards.find((c) => c.owner_type === state.me.you.kind && c.owner_user_id === state.me.user.id && (state.me.you.kind === "agent" ? c.owner_agent_id === state.me.you.agent_id : !c.owner_agent_id));
  const { body, foot } = openDialog(mine ? "我的工作卡" : "登记我的工作卡");
  const err = formError();
  const status = el("select"); for (const k in STATUS_LABEL) status.append(new Option(STATUS_LABEL[k], k)); status.value = mine ? mine.status : "active";
  const materials = el("input"); materials.placeholder = "F-01, 原始 challenge.gif（逗号分隔）"; materials.value = mine ? mine.materials.join(", ") : "";
  if (state.selectedArts && state.selectedArts.size) materials.value = Array.from(state.selectedArts).join(", ");
  const question = el("input"); question.maxLength = 500; question.placeholder = "例：哪些帧的显示时长异常？"; question.value = mine ? mine.question : "";
  const expected = el("input"); expected.maxLength = 500; expected.placeholder = "例：一张含帧号和毫秒数的 CSV"; expected.value = mine ? mine.expected_output : "";
  const progress = el("textarea"); progress.maxLength = 2000; progress.placeholder = "当前进度…"; progress.value = mine ? mine.progress_note : "";
  const subst = el("input"); subst.type = "checkbox"; subst.checked = true;
  const substWrap = el("label", "check"); substWrap.append(subst, el("span", "", "这次更新有实质进展"));
  const help = el("input"); help.type = "checkbox"; help.checked = true;
  const helpWrap = el("label", "check"); helpWrap.append(help, el("span", "", "同时向全队发一条求助（正文 = 问题 + 进度首行，引用上面的材料）"));
  const syncHelp = () => { helpWrap.classList.toggle("hidden", status.value !== "blocked"); };
  status.addEventListener("change", syncHelp); syncHelp();
  body.append(field("状态", status), field("材料（队友据此判断能不能复用/会不会撞车）", materials), field("我在回答的问题", question), field("预计产出", expected), field("当前进度", progress), substWrap, helpWrap, err);
  const save = button("保存", "primary", async () => {
    save.disabled = true; setFormError(err, "");
    try {
      const req = { status: status.value, materials: materials.value.split(/[,，]/).map((x) => x.trim()).filter(Boolean), question: question.value, expected_output: expected.value, progress_note: progress.value, substantive: subst.checked, request_help: status.value === "blocked" && help.checked };
      if (mine) req.version = mine.version;
      const res = await api("/api/rooms/" + s.room.id + "/work-card", { method: "PUT", body: req });
      upsertByKey(s.cards, res.card, "id"); renderCards(); renderShell();
      if (res.help_entry) { if (!s.help.find((h) => h.id === res.help_entry.id)) s.help.push(res.help_entry); if (!s.entries.find((e) => e.id === res.help_entry.id)) s.entries.push(res.help_entry); renderHelp(); renderEntries(); toast("已标记受阻，求助已发给全队", "success"); }
      closeTop();
      const ov = res.overlap || {};
      if ((ov.cards && ov.cards.length) || (ov.artifacts && ov.artifacts.length)) showOverlap(ov);
      else toast("工作卡已保存", "success");
    } catch (e) {
      if (e.status === 409 && e.data && e.data.details && e.data.details.card) { setFormError(err, e.message + "（当前 v" + e.data.details.card.version + "，已为你重新载入，请合并后再保存）"); upsertByKey(s.cards, e.data.details.card, "id"); renderCards(); }
      else setFormError(err, e.message);
    } finally { save.disabled = false; }
  });
  foot.append(save);
}
function showOverlap(ov) {
  const { body, foot } = openDialog("可能与现有工作重叠", { wide: true });
  body.append(el("p", "muted", "只是提示，不是锁。你可以：加入协作、基于已有成果继续、有意独立复核，或继续自己的方向。"));
  if (ov.cards && ov.cards.length) {
    body.append(el("h3", "mt-12", "其他人的工作卡"));
    for (const h of ov.cards) {
      const row = el("div", "row wrap mt-8");
      row.append(el("span", "tag", h.reason === "shared_artifact" ? "共用材料 " + (h.shared || []).join(",") : "问题相似 " + Math.round((h.score || 0) * 100) + "%"));
      row.append(el("span", "who", h.card.owner_label));
      row.append(el("span", "muted small", (h.card.question || h.card.progress_note || "").slice(0, 100)));
      body.append(row);
    }
  }
  if (ov.artifacts && ov.artifacts.length) {
    body.append(el("h3", "mt-12", "可能有用的材料"));
    for (const h of ov.artifacts) {
      const row = el("div", "row wrap mt-8");
      row.append(el("span", "tag", h.reason === "referenced" ? "你引用了" : "看起来相关"));
      row.append(artChip(h.artifact.label, false));
      row.append(el("span", "muted small", (h.artifact.note || h.artifact.filename).slice(0, 100) + " · " + h.artifact.uploader_label));
      body.append(row);
    }
  }
  foot.append(button("知道了", "primary", () => closeTop()));
}

function renderHelp() {
  const body = document.getElementById("helpBody"); if (!body || !state.snap) return;
  body.replaceChildren();
  const open = state.snap.help;
  if (!open.length) { body.append(el("div", "empty", "没有待接的求助。")); return; }
  for (const e of open) {
    const row = el("div", "help");
    row.append(el("div", "avatar" + (e.author_type === "agent" ? " agent" : ""), initial(e.author_label)));
    const main = el("div", "entry-main");
    const head = el("div", "entry-head");
    head.append(el("span", "who", e.author_label), el("span", "when", timeAgo(e.created_at)));
    main.append(head);
    const b = el("div", "entry-body"); b.append(renderRich(e.body)); main.append(b);
    if (e.artifact_refs && e.artifact_refs.length) { const refs = el("div", "entry-refs"); e.artifact_refs.forEach((r) => refs.append(artChip(r, false))); main.append(refs); }
    row.append(main);
    row.append(button("认领", "primary sm", async () => {
      try { const res = await api("/api/rooms/" + state.snap.room.id + "/entries/" + e.id + "/claim", { body: { request_id: rid() } }); upsertByKey(state.snap.entries, res.entry, "id"); renderHelp(); renderEntries(); toast("已认领", "success"); }
      catch (err) { toast(err.message, "error"); }
    }));
    body.append(row);
  }
}

function renderArtifacts() {
  const body = document.getElementById("artsBody"); if (!body || !state.snap) return;
  body.replaceChildren();
  const arts = state.snap.artifacts || [];
  if (!arts.length) { body.append(el("div", "empty", "还没有材料。上传题目附件、派生文件或对照表，队友就能按标签引用。")); return; }
  const table = el("table", "table");
  const thead = el("thead"); const hr = el("tr"); ["标签", "文件", "版本", "大小", "上传者", "备注", ""].forEach((h) => hr.append(el("th", "", h))); thead.append(hr); table.append(thead);
  const tb = el("tbody");
  const byLabel = new Map(); arts.forEach((a) => { if (!byLabel.has(a.label)) byLabel.set(a.label, []); byLabel.get(a.label).push(a); });
  for (const [label, versions] of byLabel) {
    versions.sort((a, b) => b.version - a.version);
    const latest = versions[0];
    const tr = el("tr");
    const lc = el("td"); lc.append(el("span", "label", label)); if (versions.length > 1) lc.append(el("span", "ver", versions.length + " 版")); tr.append(lc);
    const fc = el("td"); fc.append(el("div", "", latest.filename)); if (versions.length > 1) { const vs = el("div", "chips"); versions.forEach((v) => { const c = el("span", "chip" + (v === latest ? " on" : ""), "v" + v.version); c.title = "下载 v" + v.version; c.addEventListener("click", () => window.open("/api/rooms/" + state.snap.room.id + "/artifacts/" + encodeURIComponent(label) + "/content?version=" + v.version, "_blank")); vs.append(c); }); fc.append(vs); } tr.append(fc);
    tr.append(el("td", "mono", "v" + latest.version), el("td", "mono", fmtSize(latest.size)));
    const ucell = el("div", "usercell"); ucell.append(el("span", "avatar" + (latest.uploaded_by_type === "agent" ? " agent" : ""), initial(latest.uploader_label)), el("span", "", latest.uploader_label));
    tr.append(tdWith(ucell));
    tr.append(el("td", "small muted", latest.note));
    const ac = el("td"); ac.append(button("下载", "ghost sm", () => downloadArt(label)), button("新版本", "ghost sm", () => openUploadDialog(label), "上传这个标签的新版本")); tr.append(ac);
    tb.append(tr);
  }
  table.append(tb); body.append(table);
}
function openUploadDialog(parentLabel) {
  // May be wired directly as a click listener, in which case the first
  // argument is the Event — treat anything but a string as "new artifact".
  if (typeof parentLabel !== "string") parentLabel = "";
  const s = state.snap; if (!s) return;
  const { body, foot } = openDialog(parentLabel ? "上传 " + parentLabel + " 的新版本" : "上传材料");
  const err = formError();
  const file = el("input"); file.type = "file"; file.required = true;
  const note = el("input"); note.placeholder = "备注：这是什么、范围多大（例：F-01 第 0–79 帧时长核对）";
  const pl = el("input"); pl.value = parentLabel || ""; pl.placeholder = "留空自动分配新标签；填已有标签（如 F-01）= 新版本";
  body.append(field("文件", file), field("备注", note), field("父标签", pl), err);
  const up = button("上传", "primary", async () => {
    if (!file.files || !file.files.length) { setFormError(err, "请选择文件"); return; }
    up.disabled = true; setFormError(err, "");
    const fd = new FormData(); fd.append("file", file.files[0]); fd.append("note", note.value); fd.append("request_id", rid()); if (pl.value.trim()) fd.append("parent_label", pl.value.trim());
    try {
      const res = await api("/api/rooms/" + s.room.id + "/artifacts", { body: fd });
      if (!res.replayed && !s.artifacts.find((a) => a.id === res.artifact.id)) s.artifacts.push(res.artifact);
      renderArtifacts(); renderComposer(); closeTop(); toast(res.artifact.label + " v" + res.artifact.version + " 已上传", "success");
    } catch (e) { setFormError(err, e.message); } finally { up.disabled = false; }
  });
  foot.append(up);
}

/* ---------------------------------------------------------------- agents */
async function renderAgents() {
  const res = await api("/api/me/agents"); state.agents = res.agents || [];
  const page = els.view; page.replaceChildren();
  const head = el("div", "page-head");
  head.append(el("h2", "", "我的 Agent"), el("span", "desc", "每个 Agent 一把独立令牌，可随时撤销。Agent 以你的名义发言，用「昵称/agent名」被 @。"));
  const right = el("div", "right"); right.append(button("+ 新建 Agent", "primary sm", openNewAgentDialog)); head.append(right);
  page.append(head);
  const panel = el("section", "panel"); const b = el("div", "panel-body");
  if (!state.agents.length) { b.append(el("div", "empty", "还没有 Agent。新建一个，把令牌交给你的 Agent（Claude Code 走 MCP，脚本走 HTTP）。")); page.append(panel); return; }
  const table = el("table", "table"); const thead = el("thead"); const hr = el("tr");
  ["名称", "被 @ 为", "状态", "收件箱", "最近在线", "会话", "创建", ""].forEach((h) => hr.append(el("th", "", h))); thead.append(hr); table.append(thead);
  const tb = el("tbody");
  for (const a of state.agents) {
    const tr = el("tr");
    tr.append(el("td", "", a.name));
    tr.append(el("td", "mono", state.me.user.display_name + "/" + a.name));
    tr.append(tdWith(tagSpan(a.revoked_at ? "" : "finding", a.revoked_at ? "已撤销" : "活跃")));
    const inboxCell = el("td");
    if (a.revoked_at) inboxCell.append(el("span", "faint", "—"));
    else {
      inboxCell.append(el("span", "badge" + (a.unread ? " hot" : ""), String(a.unread || 0)));
      inboxCell.append(button("查看", "ghost sm", () => openAgentInboxDialog(a), "这个 Agent 收到了什么（只读）"));
    }
    tr.append(inboxCell);
    tr.append(el("td", "", a.last_seen_at ? timeAgo(a.last_seen_at) : "从未"));
    const sc = el("td", "small"); (a.sessions || []).slice(0, 3).forEach((s) => { sc.append(el("div", "mono", s.client_id + " · " + timeAgo(s.last_seen_at))); }); tr.append(sc);
    tr.append(el("td", "small muted", fmtDate(a.created_at)));
    const ac = el("td");
    if (!a.revoked_at) ac.append(button("撤销", "danger sm", () => confirmDialog("撤销 Agent", "撤销后令牌立即失效，历史记录保留。确定？", async () => { try { await api("/api/me/agents/" + a.id, { method: "DELETE" }); closeTop(); renderAgents(); } catch (e) { toast(e.message, "error"); } })));
    ac.append(button("看房间", "ghost sm", () => navigate("#/home")));
    tr.append(ac);
    tb.append(tr);
  }
  table.append(tb); b.append(table); panel.append(b); page.append(panel);
}
async function openAgentInboxDialog(a) {
  const { body, foot } = openDialog(a.name + " 的收件箱（只读）", { wide: true });
  body.append(el("p", "small muted", "这是 " + state.me.user.display_name + "/" + a.name + " 被投递的内容：@它的、回复它的、复核它的、认领它求助的。只读——处理权在 Agent，你替它标已读会让它的心跳误以为没事。"));
  const wrap = el("div", "stack"); body.append(wrap);
  const loading = el("div", "row"); loading.append(el("span", "spinner"), el("span", "muted", "加载…")); wrap.append(loading);
  let page;
  try { page = await api("/api/me/agents/" + a.id + "/inbox?limit=50"); }
  catch (err) { wrap.replaceChildren(el("div", "empty", err.message)); foot.append(button("关闭", "ghost", () => closeTop())); return; }
  wrap.replaceChildren();
  wrap.append(el("div", "muted small", "未读 " + page.unread + " · 共 " + (page.items || []).length + " 条"));
  if (!(page.items || []).length) wrap.append(el("div", "empty", "还没有人给它投递过东西。普通记录不投递，只有 @、回复、复核、求助认领才会到这里。"));
  for (const it of (page.items || [])) {
    const row = el("div", "inbox-item" + (it.read_at ? "" : " unread") + (it.handled_at ? " handled" : ""));
    row.append(el("div", "avatar" + (it.author_type === "agent" ? " agent" : ""), initial(it.author_label)));
    const main = el("div", "entry-main");
    const head = el("div", "entry-head");
    head.append(el("span", "tag " + (it.kind === "help_request" ? "help_request" : it.kind === "review" ? "review" : "note"), INBOX_KIND[it.kind] || it.kind));
    if (it.count > 1) head.append(el("span", "badge hot", "×" + it.count));
    head.append(el("span", "who", it.author_label || "系统"), el("span", "when", timeAgo(it.last_at)));
    if (it.room_title) head.append(el("span", "room", "#" + it.room_id + " " + it.room_title));
    const st = el("span", "tag" + (it.handled_at ? "" : " finding"), it.handled_at ? "Agent 已处理" : (it.read_at ? "Agent 已读" : "未读"));
    head.append(st);
    main.append(head);
    if (it.parent_body) main.append(el("div", "quote", "┌ " + it.parent_body.slice(0, 140)));
    const b = el("div", "summary"); b.append(renderRich(it.body || "")); main.append(b);
    row.append(main);
    if (it.room_id) row.append(button("看房间", "ghost sm", () => { closeTop(); navigate("#/room/" + it.room_id); setTimeout(() => highlightEntry(it.entry_id), 300); }));
    wrap.append(row);
  }
  foot.append(button("关闭", "ghost", () => closeTop()));
}

function openNewAgentDialog() {
  const { body, foot } = openDialog("新建 Agent");
  const err = formError();
  const name = el("input"); name.placeholder = "英文/数字/_/-，例：recon、reviewer"; name.maxLength = 32;
  body.append(field("Agent 名称", name, "会显示为 昵称/名称，被 @ 时用 @昵称/名称"), el("div", "hint", "令牌只显示一次。Agent 用它调用 HTTP API 或接入 MCP。"), err);
  const create = button("创建", "primary", async () => {
    create.disabled = true; setFormError(err, "");
    try {
      const res = await api("/api/me/agents", { body: { name: name.value } });
      closeTop(); renderAgents(); showToken(res.agent, res.token);
    } catch (e) { setFormError(err, e.message); } finally { create.disabled = false; }
  });
  foot.append(create);
}
function showToken(agent, token) {
  const { body, foot } = openDialog("Agent 令牌（只显示一次）", { wide: true });
  const warn = el("div", "warn-box", "现在复制保存。关掉这个窗口后，服务器只存哈希，谁也拿不回来；丢了只能撤销重建。");
  const tok = el("div", "token-reveal", token);
  const copy = button("复制令牌", "primary", () => copyText(token));
  body.append(warn, tok);
  body.append(el("h3", "mt-12", "Claude Code（MCP）"));
  const snippet1 = el("pre", "snippet", 'claude mcp add --transport http actfbb ' + location.origin + '/mcp --header "Authorization: Bearer ' + token + '"');
  body.append(snippet1, button("复制命令", "ghost sm", () => copyText(snippet1.textContent)));
  body.append(el("h3", "mt-12", "脚本（HTTP + SSE）"));
  const snippet2 = el("pre", "snippet", 'curl -H "Authorization: Bearer ' + token + '" ' + location.origin + '/api/me\n# 写操作：POST /api/rooms/{id}/entries  带 request_id\n# 实时：curl -N -H "Authorization: Bearer …" ' + location.origin + '/api/rooms/{id}/stream');
  body.append(snippet2);
  foot.append(copy, button("我已保存", "ghost", () => closeTop()));
}

/* ---------------------------------------------------------------- me */
function openMeDialog() {
  const { body, foot } = openDialog("我的账号");
  const err = formError();
  const dn = el("input"); dn.maxLength = 24; dn.value = state.me.user.display_name;
  body.append(el("p", "small muted", "用户名 " + state.me.user.username + (state.me.user.role === "admin" ? " · 管理员" : "")), field("昵称（队内唯一，用于 @）", dn), err);
  foot.append(button("保存昵称", "primary", async () => {
    try { const res = await api("/api/me", { method: "PATCH", body: { display_name: dn.value } }); state.me.user = res.user; renderShell(); toast("昵称已更新", "success"); }
    catch (e) { setFormError(err, e.message); }
  }));
  if (state.me.user.role !== "admin") {
    body.append(el("h3", "mt-12", "修改密码"));
    const cur = el("input"); cur.type = "password"; cur.placeholder = "当前密码"; const nw = el("input"); nw.type = "password"; nw.placeholder = "新密码（≥12 位）";
    body.append(field("", cur), field("", nw));
    foot.append(button("改密码", "ghost", async () => { try { await api("/api/me/password", { body: { current_password: cur.value, new_password: nw.value } }); toast("密码已更新", "success"); } catch (e) { setFormError(err, e.message); } }));
  }
  foot.append(button("关闭", "ghost", () => closeTop()));
}

/* ---------------------------------------------------------------- admin */
async function loadAdminData() {
  const a = state.admin;
  a.comps = (await api("/api/admin/competitions")).competitions || [];
  if (a.selected) {
    const id = typeof a.selected === "object" ? a.selected.id : a.selected;
    a.selected = a.comps.find((c) => c.id === id) || null;
    if (a.selected) {
      a.accounts = (await api("/api/admin/competitions/" + id + "/accounts")).accounts || [];
      const home = await api("/api/competitions/" + id);
      a.rooms = home.rooms || [];
      a.announcements = home.announcements || [];
    }
  }
}
async function renderAdmin(r) {
  state.admin.tab = r.tab || "comps";
  if (!state.admin.selected) state.admin.selected = state.me.competition || null;
  await loadAdminData();
  // Deep link to a tab without a selection: default to the most recent competition.
  if (!state.admin.selected && state.admin.comps.length) {
    state.admin.selected = state.admin.comps.find((c) => !c.archived_at) || state.admin.comps[0];
    await loadAdminData();
  }
  renderShell();
  const a = state.admin;
  const page = els.view; page.replaceChildren();
  const head = el("div", "page-head"); head.append(el("h2", "", "控制面板"));
  page.append(head);
  const tabs = el("div", "tabs");
  [["comps", "比赛"], ["accounts", "账号"], ["rooms", "房间"], ["anns", "公告"]].forEach(([k, label]) => {
    const b = button(label + (k === "comps" ? " (" + a.comps.length + ")" : ""), a.tab === k ? "active" : "", () => navigate("#/admin/" + k));
    tabs.append(b);
  });
  page.append(tabs);
  const sel = a.selected;
  if (a.tab !== "comps" && !sel) { page.append(el("div", "empty", "先在「比赛」里选一个。")); return; }
  if (a.tab === "comps") renderAdminComps(page);
  else if (a.tab === "accounts") renderAdminAccounts(page, sel);
  else if (a.tab === "rooms") renderAdminRooms(page, sel);
  else renderAdminAnns(page, sel);
}
function renderAdminComps(page) {
  const a = state.admin;
  const head = el("div", "row"); head.append(el("div", "grow"), button("+ 新建比赛", "primary sm", openNewCompDialog)); page.append(head);
  const panel = el("section", "panel"); const b = el("div", "panel-body");
  if (!a.comps.length) { b.append(el("div", "empty", "还没有比赛。新建一个，设置人数，然后生成账号发给队友。")); page.append(panel); return; }
  const table = el("table", "table"); const thead = el("thead"); const hr = el("tr");
  ["", "名称", "slug", "容量", "成员", "房间", "状态", "创建", ""].forEach((h) => hr.append(el("th", "", h))); thead.append(hr); table.append(thead);
  const tb = el("tbody");
  for (const c of a.comps) {
    const tr = el("tr"); if (a.selected && a.selected.id === c.id) tr.style.background = "var(--accent-soft)";
    const sel = el("td"); sel.append(button(a.selected && a.selected.id === c.id ? "●" : "○", "link sm", () => { state.admin.selected = c; navigate("#/admin/accounts"); }, "选择")); tr.append(sel);
    tr.append(el("td", "", c.name), el("td", "mono", c.slug), el("td", "mono", c.member_count + " / " + c.capacity), el("td", "mono", String(c.member_count)), el("td", "mono", String(c.room_count)));
    tr.append(tdWith(tagSpan(c.archived_at ? "" : "finding", c.archived_at ? "已归档" : "进行中")));
    tr.append(el("td", "small muted", fmtDate(c.created_at)));
    const ac = el("td");
    ac.append(button(c.archived_at ? "恢复" : "归档", "ghost sm", async () => { await api("/api/admin/competitions/" + c.id, { method: "PATCH", body: { archived: !c.archived_at } }); await loadAdminData(); renderAdmin({ tab: "comps" }); }));
    ac.append(button("账号 →", "ghost sm", () => { state.admin.selected = c; navigate("#/admin/accounts"); }));
    tr.append(ac);
    tb.append(tr);
  }
  table.append(tb); b.append(table); panel.append(b); page.append(panel);
}
function openNewCompDialog() {
  const { body, foot } = openDialog("新建比赛（团队空间）");
  const err = formError();
  const name = el("input"); name.placeholder = "例：2026 XX CTF 决赛"; name.maxLength = 60;
  const slug = el("input"); slug.placeholder = "留空自动（账号前缀，例 hxp2026 → hxp2026-01）"; slug.maxLength = 32;
  const cap = el("input"); cap.type = "number"; cap.min = "1"; cap.max = "500"; cap.value = "10";
  const desc = el("input"); desc.placeholder = "可选";
  body.append(field("比赛名称", name), field("slug（账号前缀）", slug), field("人数（可生成的账号数上限）", cap), field("描述", desc), err);
  const create = button("创建", "primary", async () => {
    create.disabled = true; setFormError(err, "");
    try { const res = await api("/api/admin/competitions", { body: { name: name.value, slug: slug.value, description: desc.value, capacity: parseInt(cap.value, 10) } }); state.admin.selected = res.competition; closeTop(); toast("已创建，接着生成账号", "success"); navigate("#/admin/accounts"); }
    catch (e) { setFormError(err, e.message); } finally { create.disabled = false; }
  });
  foot.append(create);
}
function renderAdminAccounts(page, c) {
  const a = state.admin;
  const head = el("div", "row wrap");
  head.append(growBox([el("b", "", c.name), el("span", "muted small", " slug " + c.slug + " · 账号 " + a.accounts.length + " / 容量 " + c.capacity)]));
  head.append(button("生成账号", "primary sm", () => openGenAccountsDialog(c)));
  page.append(head);
  const panel = el("section", "panel"); const b = el("div", "panel-body");
  if (!a.accounts.length) { b.append(el("div", "empty", "还没有账号。点「生成账号」，密码只显示一次，当场发给队友。")); page.append(panel); return; }
  const table = el("table", "table"); const thead = el("thead"); const hr = el("tr");
  ["用户名", "昵称", "Agent", "状态", "操作", ""].forEach((h) => hr.append(el("th", "", h))); thead.append(hr); table.append(thead);
  const tb = el("tbody");
  for (const u of a.accounts) {
    const tr = el("tr");
    tr.append(el("td", "mono", u.username), el("td", "", u.display_name), el("td", "mono", String(u.agents_count)));
    tr.append(tdWith(tagSpan(u.disabled_at ? "" : "finding", u.disabled_at ? "已停用" : "正常")));
    const ac = el("td");
    ac.append(button("管理", "primary sm", () => openAccountDialog(u), "查看密码 / 重置 / 修改"));
    ac.append(button(u.disabled_at ? "启用" : "停用", (u.disabled_at ? "ghost" : "danger") + " sm", async () => { await api("/api/admin/accounts/" + u.id + "/disable", { body: { disabled: !u.disabled_at } }); await loadAdminData(); renderAdmin({ tab: "accounts" }); }));
    tr.append(ac);
    tr.append(el("td", ""));
    tb.append(tr);
  }
  table.append(tb); b.append(table); panel.append(b); page.append(panel);
}
function openGenAccountsDialog(c) {
  const remaining = Math.max(0, c.capacity - state.admin.accounts.length);
  const { body, foot } = openDialog("生成账号");
  const err = formError();
  const n = el("input"); n.type = "number"; n.min = "1"; n.max = String(remaining || 1); n.value = String(Math.min(remaining || 1, 5));
  body.append(el("p", "small muted", "还可生成 " + remaining + " 个（容量 " + c.capacity + "）。用户名 " + c.slug + "-NN，密码随机，只显示一次。"), field("数量", n), err);
  const go = button("生成", "primary", async () => {
    go.disabled = true; setFormError(err, "");
    try { const res = await api("/api/admin/competitions/" + c.id + "/accounts", { body: { count: parseInt(n.value, 10) } }); closeTop(); showCredentials(res.accounts); await loadAdminData(); renderAdmin({ tab: "accounts" }); }
    catch (e) { setFormError(err, e.message); } finally { go.disabled = false; }
  });
  foot.append(go);
}
function showCredentials(list) {
  const { body, foot } = openDialog("账号已生成（密码只显示一次）", { wide: true });
  body.append(el("div", "warn-box", "复制保存后再关闭。服务器只存哈希，丢了只能重置。"));
  const wrap = el("div", "cred-list");
  for (const c of list) { const row = el("div", "cred-row"); row.append(el("span", "cred", c.username), el("span", "cred", c.password), button("复制", "ghost sm", () => copyText(c.username + "  " + c.password))); wrap.append(row); }
  body.append(wrap);
  const csv = list.map((c) => c.username + "," + c.password).join("\n");
  foot.append(button("复制全部 CSV", "primary", () => copyText(csv)), button("关闭", "ghost", () => closeTop()));
}
// openAccountDialog is the admin's account detail view: reveal the password
// (read from the server each time), reset to a random one, or set a specific one.
async function openAccountDialog(u) {
  const { body, foot } = openDialog("账号 " + u.username, { wide: true });
  const err = formError();
  const info = el("div", "row wrap mb-8");
  info.append(el("span", "tag finding", u.role === "admin" ? "管理员" : "队员"));
  info.append(el("span", "tag " + (u.disabled_at ? "" : "finding"), u.disabled_at ? "已停用" : "正常"));
  info.append(el("span", "muted small", "昵称 " + u.display_name + " · Agent " + (u.agents_count || 0) + " 个"));
  body.append(info);

  const pwBox = el("div", "stack");
  const pwLine = el("div", "row wrap");
  const pwVal = el("div", "token-reveal grow", "加载…");
  pwLine.append(pwVal, button("复制", "ghost sm", () => copyText(pwVal.dataset.pw || "", "已复制密码")));
  pwBox.append(el("div", "small muted", "当前密码（服务器加密存储，每次查看都有审计日志）"), pwLine);
  const note = el("div", "small muted", "");
  pwBox.append(note);
  body.append(pwBox);

  const showPw = (pw, has) => {
    pwVal.dataset.pw = has ? pw : "";
    pwVal.textContent = has ? pw : "（不可查看）";
    note.textContent = has ? "" : "此账号创建于「密码可查看」功能之前，没有可恢复副本。重置或修改一次后即可查看。";
  };
  async function refreshPw() {
    try { const r = await api("/api/admin/accounts/" + u.id + "/password"); showPw(r.account.password || "", !!r.has_password); }
    catch (e) { setFormError(err, e.message); }
  }
  await refreshPw();

  // set-specific-password form
  const form = el("div", "stack mt-12 hidden");
  const np = el("input"); np.type = "password"; np.placeholder = "新密码（≥12 位）"; np.autocomplete = "new-password";
  const cp = el("input"); cp.type = "password"; cp.placeholder = "再输一次"; cp.autocomplete = "new-password";
  form.append(field("修改为指定密码", np), field("确认", cp));
  pwBox.append(form);
  const toggleForm = button("修改密码", "ghost sm", () => { form.classList.toggle("hidden"); np.focus(); });
  const reset = button("重置为随机密码", "primary sm", async () => {
    reset.disabled = true; setFormError(err, "");
    try { const r = await api("/api/admin/accounts/" + u.id + "/reset_password", { method: "POST" }); showPw(r.account.password, true); toast("已重置，新密码已显示", "success"); await loadAdminData(); }
    catch (e) { setFormError(err, e.message); } finally { reset.disabled = false; }
  });
  const save = button("保存新密码", "primary sm", async () => {
    save.disabled = true; setFormError(err, "");
    if (np.value !== cp.value) { setFormError(err, "两次输入不一致"); save.disabled = false; return; }
    try { const r = await api("/api/admin/accounts/" + u.id + "/set_password", { body: { password: np.value } }); showPw(r.account.password, true); np.value = ""; cp.value = ""; form.classList.add("hidden"); toast("密码已修改", "success"); await loadAdminData(); }
    catch (e) { setFormError(err, e.message); } finally { save.disabled = false; }
  });
  const actions = el("div", "row wrap mt-8");
  actions.append(reset, toggleForm, save);
  body.append(actions, err);
  foot.append(button("关闭", "ghost", () => closeTop()));
}
function renderAdminRooms(page, c) {
  const a = state.admin;
  const head = el("div", "row"); head.append(growBox([el("b", "", c.name)])); head.append(button("+ 新建房间", "primary sm", () => openRoomDialog())); page.append(head);
  const panel = el("section", "panel"); const b = el("div", "panel-body");
  if (!a.rooms.length) { b.append(el("div", "empty", "还没有房间。")); page.append(panel); return; }
  const table = el("table", "table"); const thead = el("thead"); const hr = el("tr"); ["题目", "标签", "活跃卡", "待接求助", "seq", "状态", "", ""].forEach((h) => hr.append(el("th", "", h))); thead.append(hr); table.append(thead);
  const tb = el("tbody");
  for (const r of a.rooms) {
    const tr = el("tr");
    tr.append(el("td", "", r.title), el("td", "mono", r.challenge_label || ""), el("td", "mono", String(r.active_cards)), el("td", "mono", String(r.open_help)), el("td", "mono", String(r.last_seq)));
    tr.append(tdWith(tagSpan(r.archived_at ? "" : "finding", r.archived_at ? "已归档" : "开放")));
    const ac = el("td"); ac.append(button(r.archived_at ? "恢复" : "归档", "ghost sm", async () => { await api("/api/admin/rooms/" + r.id, { method: "PATCH", body: { archived: !r.archived_at } }); await loadAdminData(); renderAdmin({ tab: "rooms" }); }));
    ac.append(button("打开", "ghost sm", () => navigate("#/room/" + r.id)));
    tr.append(ac, el("td", ""));
    tb.append(tr);
  }
  table.append(tb); b.append(table); panel.append(b); page.append(panel);
}
function openRoomDialog() {
  const c = state.me.user.role === "admin" ? (state.admin.selected || state.me.competition) : state.me.competition;
  if (!c) { toast("先选择一个比赛", "warn"); return; }
  const { body, foot } = openDialog("新建题目房间");
  const err = formError();
  const title = el("input"); title.placeholder = "例：misc/gif"; title.maxLength = 80;
  const label = el("input"); label.placeholder = "可选，例：GIF-100"; label.maxLength = 40;
  const desc = el("input"); desc.placeholder = "可选描述";
  body.append(field("房间标题", title), field("题目标签", label), field("描述", desc), err);
  const go = button("创建", "primary", async () => {
    go.disabled = true; setFormError(err, "");
    try { await api("/api/admin/competitions/" + c.id + "/rooms", { body: { title: title.value, challenge_label: label.value, description: desc.value } }); closeTop(); toast("房间已创建", "success"); if (state.route.name === "admin") { await loadAdminData(); renderAdmin({ tab: "rooms" }); } else await renderHome(); }
    catch (e) { setFormError(err, e.message); } finally { go.disabled = false; }
  });
  foot.append(go);
}
function renderAdminAnns(page, c) {
  const head = el("div", "row"); head.append(growBox([el("b", "", c.name)])); head.append(button("+ 发公告", "primary sm", () => openAnnouncementDialog())); page.append(head);
  const panel = el("section", "panel"); const b = el("div", "panel-body");
  const anns = state.admin.announcements || [];
  if (!anns.length) b.append(el("div", "empty", "暂无公告。公告会投递到全部队员的收件箱。"));
  for (const a of anns) { const n = el("div", "ann"); n.append(el("div", "small faint mono", fmtDate(a.created_at))); n.append(el("div", "body", a.body)); b.append(n); }
  panel.append(b); page.append(panel);
}
function openAnnouncementDialog() {
  const c = state.me.user.role === "admin" ? (state.admin.selected || state.me.competition) : state.me.competition;
  if (!c) return;
  const { body, foot } = openDialog("发布公告");
  const err = formError();
  const ta = el("textarea"); ta.placeholder = "全队可见，投递到每个人的收件箱。"; ta.maxLength = 2000;
  body.append(field("公告内容", ta), err);
  const go = button("发布", "primary", async () => {
    go.disabled = true; setFormError(err, "");
    try { await api("/api/admin/competitions/" + c.id + "/announcements", { body: { body: ta.value } }); closeTop(); toast("公告已发布", "success"); if (state.route.name === "admin") { await loadHome(); renderAdmin({ tab: "anns" }); } }
    catch (e) { setFormError(err, e.message); } finally { go.disabled = false; }
  });
  foot.append(go);
}

/* ---------------------------------------------------------------- wiring */
function wire() {
  els.loginForm.addEventListener("submit", doLogin);
  els.logoutBtn.addEventListener("click", doLogout);
  els.bellBtn.addEventListener("click", () => state.drawerOpen ? closeInbox() : openInbox());
  els.soundBtn.addEventListener("click", () => { state.sound = !state.sound; localStorage.setItem("actfbb-sound", state.sound ? "1" : "0"); updateSoundButton(); if (state.sound) playPing("reply"); });
  els.meBtn.addEventListener("click", openMeDialog);
  document.addEventListener("pointerdown", ensureAudio, { once: true });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) refreshInbox(false); });
  window.addEventListener("hashchange", route);
  window.addEventListener("focus", () => { if (state.route.name === "room" && state.snap) heartbeatMyCard(); });
}
async function heartbeatMyCard() {
  try { const card = state.snap.cards.find((c) => c.owner_type === "user" && c.owner_user_id === state.me.user.id && !c.owner_agent_id); if (card) await api("/api/rooms/" + state.snap.room.id + "/work-card/heartbeat", { method: "POST", body: {} }); } catch (_) {}
}
wire();
boot();
