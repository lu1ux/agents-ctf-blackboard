#!/usr/bin/env node
// Headless-Chrome UI smoke test for Agents CTF Blackboard.
// Drives two isolated browser instances (admin→member1, member2) over CDP
// and asserts the real DOM after each step. Collects console errors.
//
//   node scripts/ui-smoke.mjs http://127.0.0.1:8848 admin admin-password
//
// Requires Google Chrome at the usual macOS/Linux path (override with CHROME).
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const BASE = process.argv[2] || "http://127.0.0.1:8848";
const ADMIN_USER = process.argv[3] || "admin";
const ADMIN_PASS = process.argv[4] || "";
const CHROME = process.env.CHROME || "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
if (!ADMIN_PASS) { console.error("usage: ui-smoke.mjs <base-url> <admin-user> <admin-pass>"); process.exit(2); }

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const results = [];
const consoleErrors = [];
function step(name, ok, detail) {
  results.push({ name, ok, detail });
  console.log((ok ? "  ✓ " : "  ✗ ") + name + (detail ? "  — " + detail : ""));
}
function assert(name, cond, detail) { step(name, !!cond, cond ? "" : detail); if (!cond) throw new Error("step failed: " + name + (detail ? " — " + detail : "")); }

// ------------------------------------------------------------ CDP client
class Browser {
  constructor(port) { this.port = port; this.id = 0; this.pending = new Map(); this.events = []; this.listeners = []; }
  async launch() {
    this.dir = mkdtempSync(join(tmpdir(), "actfbb-ui-"));
    // SMOKE_IGNORE_CERT=1 lets the test hit https://localhost behind Caddy's internal CA.
    const extra = process.env.SMOKE_IGNORE_CERT ? ["--ignore-certificate-errors", "--allow-insecure-localhost"] : [];
    this.proc = spawn(CHROME, ["--headless=new", "--remote-debugging-port=" + this.port, "--user-data-dir=" + this.dir,
      "--no-first-run", "--no-default-browser-check", "--disable-gpu", "--window-size=1400,1000", ...extra, "about:blank"], { stdio: "ignore" });
    let targets;
    for (let i = 0; i < 50; i++) { try { targets = await (await fetch(`http://127.0.0.1:${this.port}/json`)).json(); if (targets.find((t) => t.type === "page")) break; } catch {} await sleep(100); }
    const page = targets.find((t) => t.type === "page");
    this.ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((res, rej) => { this.ws.onopen = res; this.ws.onerror = rej; });
    this.ws.onmessage = (m) => {
      const msg = JSON.parse(m.data);
      if (msg.id && this.pending.has(msg.id)) { const { res, rej } = this.pending.get(msg.id); this.pending.delete(msg.id); msg.error ? rej(new Error(msg.error.message)) : res(msg.result); return; }
      this.events.push(msg);
      if (msg.method === "Runtime.exceptionThrown") consoleErrors.push("exception: " + (msg.params.exceptionDetails.exception?.description || msg.params.exceptionDetails.text));
      if (msg.method === "Runtime.consoleAPICalled" && (msg.params.type === "error" || msg.params.type === "warning")) consoleErrors.push(msg.params.type + ": " + msg.params.args.map((a) => a.value ?? a.description ?? "").join(" "));
      if (msg.method === "Log.entryAdded" && msg.params.entry.level === "error") consoleErrors.push("log: " + msg.params.entry.text + " " + (msg.params.entry.url || ""));
    };
    await this.send("Runtime.enable"); await this.send("Page.enable"); await this.send("Log.enable"); await this.send("Network.enable"); await this.send("DOM.enable");
  }
  // setFile attaches a real file to an <input type=file> via CDP.
  async setFile(sel, path) {
    const { root } = await this.send("DOM.getDocument", { depth: 0 });
    const { nodeId } = await this.send("DOM.querySelector", { nodeId: root.nodeId, selector: sel });
    if (!nodeId) throw new Error("no file input for " + sel);
    await this.send("DOM.setFileInputFiles", { files: [path], nodeId });
  }
  send(method, params = {}) { const id = ++this.id; return new Promise((res, rej) => { this.pending.set(id, { res, rej }); this.ws.send(JSON.stringify({ id, method, params })); }); }
  async eval(expr) { const r = await this.send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true }); if (r.exceptionDetails) throw new Error("eval: " + (r.exceptionDetails.exception?.description || r.exceptionDetails.text)); return r.result.value; }
  async goto(url) { await this.send("Page.navigate", { url }); await sleep(300); }
  async waitFor(expr, timeout = 8000, label = expr) { const t0 = Date.now(); while (Date.now() - t0 < timeout) { try { if (await this.eval(expr)) return true; } catch {} await sleep(120); } throw new Error("timeout waiting for: " + label); }
  async close() { try { this.ws.close(); } catch {} try { this.proc.kill(); } catch {} try { rmSync(this.dir, { recursive: true, force: true }); } catch {} }
}

// ------------------------------------------------------------ DOM helpers (in page)
const dom = {
  visible: (sel) => `(()=>{const n=document.querySelector(${JSON.stringify(sel)});return !!n && !n.classList.contains('hidden') && getComputedStyle(n).display!=='none';})()`,
  text: (sel) => `(()=>{const n=document.querySelector(${JSON.stringify(sel)});return n?n.textContent:'';})()`,
  count: (sel) => `document.querySelectorAll(${JSON.stringify(sel)}).length`,
  set_input: (sel, value) => `(()=>{const n=document.querySelector(${JSON.stringify(sel)}); if(!n) return false; n.value=${JSON.stringify(value)}; n.dispatchEvent(new Event('input',{bubbles:true})); return true;})()`,
  click_text: (sel, text) => `(()=>{const bs=[...document.querySelectorAll(${JSON.stringify(sel)})]; const b=bs.find(x=>x.textContent.trim().includes(${JSON.stringify(text)})); if(!b) return false; b.click(); return true;})()`,
  click: (sel) => `(()=>{const n=document.querySelector(${JSON.stringify(sel)}); if(!n) return false; n.click(); return true;})()`,
  submit: (sel) => `(()=>{const n=document.querySelector(${JSON.stringify(sel)}); if(!n) return false; n.requestSubmit(); return true;})()`,
};

async function login(b, user, pass) {
  await b.goto(BASE + "/#/login");
  await b.waitFor(dom.visible("#loginView"), 8000, "login view");
  await b.eval(dom.set_input("#loginUser", user));
  await b.eval(dom.set_input("#loginPass", pass));
  await b.eval(dom.submit("#loginForm"));
  await b.waitFor(dom.visible("#appView"), 8000, "app view after login");
}

// ------------------------------------------------------------ scenario
const adminB = new Browser(9333), m2B = new Browser(9334);
let ok = false;
// Scratch files for the upload steps.
const tmpDir = mkdtempSync(join(tmpdir(), "actfbb-smoke-"));
const FILE1 = join(tmpDir, "frames.csv"), FILE2 = join(tmpDir, "frames_v2.csv");
writeFileSync(FILE1, "frame,ms\n0,100\n1,200\n"); writeFileSync(FILE2, "frame,ms\n0,100\n1,200\n2,100\n");
const NEW_PW2 = "Smoke-Pass-2026!", NEW_PW1 = "Smoke-Member1-Pass!";
try {
  await adminB.launch(); await m2B.launch();
  console.log("Admin / member 1 browser:");
  await adminB.goto(BASE + "/");
  await adminB.waitFor(dom.visible("#loginView"), 8000, "boot → login view");
  step("boot: unauthenticated → login form", true);

  await adminB.eval(dom.set_input("#loginUser", ADMIN_USER));
  await adminB.eval(dom.set_input("#loginPass", ADMIN_PASS));
  await adminB.eval(dom.submit("#loginForm"));
  await adminB.waitFor(dom.visible("#appView"), 8000, "app view");
  await adminB.waitFor(`document.querySelector('#nav').textContent.includes('控制面板')`, 5000, "admin nav");
  step("admin login → control panel nav", true);

  // new competition
  await adminB.eval(`location.hash='#/admin/comps'`); await sleep(400);
  await adminB.waitFor(dom.count(".tabs button") + ">=4", 5000, "admin tabs");
  assert("admin: comps tab renders", await adminB.eval(`document.querySelector('#view').textContent.includes('新建比赛')`));
  await adminB.eval(dom.click_text("#view button", "新建比赛")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "new comp dialog");
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input')].forEach(i=>{ if(i.placeholder.includes('XX CTF')) i.value='UI Smoke 赛'; if(i.placeholder.includes('hxp2026')) i.value='uismoke'; if(i.type==='number') i.value='5'; })`);
  await adminB.eval(dom.click_text("dialog[open] button", "创建")); await sleep(500);
  await adminB.waitFor(`location.hash==='#/admin/accounts'`, 5000, "redirect to accounts tab");
  step("admin: create competition → accounts tab", true);

  // generate 2 accounts
  await adminB.eval(dom.click_text("#view button", "生成账号")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "gen dialog");
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input[type=number]')].forEach(i=>i.value='2')`);
  await adminB.eval(dom.click_text("dialog[open] button", "生成")); await sleep(700);
  await adminB.waitFor(`document.querySelector('dialog[open] .cred-list')`, 5000, "credentials dialog");
  const creds = await adminB.eval(`[...document.querySelectorAll('dialog[open] .cred-row')].map(r=>[...r.querySelectorAll('.cred')].map(c=>c.textContent))`);
  assert("admin: generated 2 accounts", creds.length === 2 && creds[0][0].startsWith("uismoke-"), JSON.stringify(creds));
  await adminB.eval(dom.click_text("dialog[open] button", "关闭")); await sleep(200);
  assert("admin: accounts table lists 2", (await adminB.eval(dom.count("#view tbody tr"))) === 2);

  // account dialog: reveal (fresh accounts carry a revealable copy) → reset → set a specific password
  await adminB.eval(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='${creds[1][0]}').querySelector('button[title*="查看密码"]').click()`);
  await adminB.waitFor(`document.querySelector('dialog[open] .token-reveal') && document.querySelector('dialog[open] .token-reveal').textContent!=='加载…'`, 4000, "account dialog reveal");
  const shown0 = await adminB.eval(`document.querySelector('dialog[open] .token-reveal').textContent`);
  assert("admin: account dialog reveals the generated password", shown0 === creds[1][1], shown0);
  await adminB.eval(dom.click_text("dialog[open] button", "重置为随机密码"));
  await adminB.waitFor(`(()=>{const t=document.querySelector('dialog[open] .token-reveal').textContent; return t!==${JSON.stringify(shown0)} && /^[A-Za-z0-9]{16}$/.test(t)})()`, 4000, "random password shown");
  const shown1 = await adminB.eval(`document.querySelector('dialog[open] .token-reveal').textContent`);
  assert("admin: reset to random shows a new 16-char password", shown1 !== creds[1][1], shown1);
  await adminB.eval(dom.click_text("dialog[open] button", "修改密码")); await sleep(200);
  await adminB.waitFor(`document.querySelectorAll('dialog[open] input[type=password]').length===2`, 2000, "set form");
  await adminB.eval(`(()=>{const i=document.querySelectorAll('dialog[open] input[type=password]'); i[0].value=${JSON.stringify(NEW_PW2)}; i[1].value=${JSON.stringify(NEW_PW2)};})()`);
  await adminB.eval(dom.click_text("dialog[open] button", "保存新密码"));
  await adminB.waitFor(`document.querySelector('dialog[open] .token-reveal').textContent===${JSON.stringify(NEW_PW2)}`, 4000, "set password shown");
  step("admin: set a specific password from the account dialog", true);
  await adminB.eval(dom.click_text("dialog[open] button", "关闭")); await sleep(200);
  creds[1][1] = NEW_PW2; // member 2 logs in with the admin-set password

  // disable / enable
  await adminB.eval(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='${creds[1][0]}').querySelector('button.danger').click()`); await sleep(500);
  await adminB.waitFor(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='${creds[1][0]}').textContent.includes('已停用')`, 4000, "disabled tag");
  const loginDisabled = await adminB.eval(`fetch('/api/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:${JSON.stringify(creds[1][0])},password:${JSON.stringify(NEW_PW2)}})}).then(r=>r.status)`);
  assert("admin: disabled account cannot log in", loginDisabled === 403, "HTTP " + loginDisabled);
  await adminB.eval(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='${creds[1][0]}').querySelector('button.ghost.sm').click()`); await sleep(500);
  await adminB.waitFor(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='${creds[1][0]}').textContent.includes('正常')`, 4000, "enabled tag");
  step("admin: disable / enable account", true);

  // create room
  await adminB.eval(`location.hash='#/admin/rooms'`); await sleep(400);
  await adminB.eval(dom.click_text("#view button", "新建房间")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "room dialog");
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input')].forEach(i=>{ if(i.placeholder.includes('misc')) i.value='misc/gif'; if(i.placeholder.includes('GIF')) i.value='GIF-100'; })`);
  await adminB.eval(dom.click_text("dialog[open] button", "创建")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view tbody tr') && document.querySelector('#view').textContent.includes('misc/gif')`, 5000, "room row");
  step("admin: create room", true);

  // archive / restore the room
  await adminB.eval(dom.click_text("#view tbody tr button", "归档")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view tbody tr').textContent.includes('已归档')`, 4000, "room archived tag");
  await adminB.eval(dom.click_text("#view tbody tr button", "恢复")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view tbody tr').textContent.includes('开放')`, 4000, "room reopened tag");
  step("admin: archive / restore room", true);

  // announcement
  await adminB.eval(`location.hash='#/admin/anns'`); await sleep(400);
  await adminB.eval(dom.click_text("#view button", "发公告")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "ann dialog");
  await adminB.eval(`document.querySelector('dialog[open] textarea').value='开赛了，先登记工作卡再动手'`);
  await adminB.eval(dom.click_text("dialog[open] button", "发布")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view').textContent.includes('开赛了')`, 5000, "announcement listed");
  step("admin: post announcement", true);

  // archive / restore the competition (blocking account generation while archived)
  await adminB.eval(`location.hash='#/admin/comps'`); await sleep(400);
  await adminB.eval(dom.click_text("#view tbody tr button", "归档")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view tbody tr').textContent.includes('已归档')`, 4000, "comp archived tag");
  const genBlocked = await adminB.eval(`(()=>{const id=location.hash; return fetch('/api/admin/competitions/1/accounts',{method:'POST',headers:{'Content-Type':'application/json'},body:'{"count":1}'}).then(r=>r.status)})()`);
  assert("admin: archived competition refuses new accounts", genBlocked === 400, "HTTP " + genBlocked);
  await adminB.eval(dom.click_text("#view tbody tr button", "恢复")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#view tbody tr').textContent.includes('进行中')`, 4000, "comp restored tag");
  step("admin: archive / restore competition", true);

  // logout → member 1
  await adminB.eval(dom.click("#logoutBtn")); await sleep(300);
  await adminB.waitFor(dom.visible("#loginView"), 5000, "login after logout");
  const [[u1, p1], [u2, p2]] = creds;
  await login(adminB, u1, p1);
  await adminB.waitFor(`document.querySelector('#view').textContent.includes('UI Smoke 赛')`, 6000, "home renders competition");
  assert("member1: home shows room", await adminB.eval(`document.querySelector('#view').textContent.includes('misc/gif')`));
  assert("member1: home shows announcement", await adminB.eval(`document.querySelector('#view').textContent.includes('开赛了')`));
  const unread0 = await adminB.eval(dom.text("#bellBadge"));
  step("member1: inbox badge shows announcement", unread0 === "1", "badge=" + unread0);

  // me dialog: rename + change own password
  await adminB.eval(dom.click("#meBtn")); await sleep(300);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "me dialog");
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input')].find(i=>i.value===${JSON.stringify(u1)}).value='烟测员'`);
  await adminB.eval(dom.click_text("dialog[open] button", "保存昵称")); await sleep(400);
  await adminB.waitFor(`document.querySelector('#meBtn').textContent==='烟测员'`, 4000, "topbar shows new display name");
  await adminB.eval(`(()=>{const i=document.querySelectorAll('dialog[open] input[type=password]'); i[0].value=${JSON.stringify(p1)}; i[1].value=${JSON.stringify(NEW_PW1)};})()`);
  await adminB.eval(dom.click_text("dialog[open] button", "改密码")); await sleep(600);
  const newPwLogin = await adminB.eval(`fetch('/api/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:${JSON.stringify(u1)},password:${JSON.stringify(NEW_PW1)}})}).then(r=>r.status)`);
  assert("member1: changed own password works", newPwLogin === 200, "HTTP " + newPwLogin);
  await adminB.eval(dom.click_text("dialog[open] button", "关闭")); await sleep(200);
  step("member1: rename + change password via the me dialog", true);

  // open room
  await adminB.eval(`document.querySelector('.room-card').click()`); await sleep(500);
  await adminB.waitFor(dom.visible("#entriesBody"), 6000, "room page");
  assert("room: four panels render", (await adminB.eval(dom.count("#cardsBody, #helpBody, #artsBody, #entriesBody"))) === 4);
  assert("room: composer present", await adminB.eval(`!!document.querySelector('#composerText')`));
  const roomURL = await adminB.eval(`location.href`);
  const roomID = roomURL.match(/#\/room\/(\d+)/)[1];

  // upload artifact (multipart via the real file input), then a new version, then verify content
  await adminB.eval(dom.click_text("#view .page-head button", "上传材料")); await sleep(300);
  await adminB.waitFor(dom.visible("dialog[open] input[type=file]"), 3000, "upload dialog");
  await adminB.setFile("dialog[open] input[type=file]", FILE1);
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input')].find(i=>i.placeholder.includes('备注')).value='前 2 帧时长'`);
  await adminB.eval(dom.click_text("dialog[open] button", "上传")); await sleep(700);
  await adminB.waitFor(`document.querySelector('#artsBody').textContent.includes('F-01') && document.querySelector('#artsBody').textContent.includes('frames.csv')`, 5000, "F-01 listed");
  await adminB.eval(dom.click_text("#artsBody button", "新版本")); await sleep(300);
  await adminB.waitFor(dom.visible("dialog[open] input[type=file]"), 3000, "new-version dialog");
  await adminB.setFile("dialog[open] input[type=file]", FILE2);
  await adminB.eval(dom.click_text("dialog[open] button", "上传")); await sleep(700);
  await adminB.waitFor(`document.querySelector('#artsBody').textContent.includes('2 版')`, 5000, "F-01 has 2 versions");
  const dl = await adminB.eval(`fetch('/api/rooms/${roomID}/artifacts/F-01/content?version=1').then(async r=>r.status+'|'+await r.text())`);
  assert("room: artifact upload + new version + download v1 content", dl === "200|" + "frame,ms\n0,100\n1,200\n", dl);
  step("room: upload artifact, publish v2, download v1", true);

  // work card
  await adminB.eval(dom.click_text("#view button", "我的工作卡")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "card dialog");
  const helpHiddenActive = await adminB.eval(`[...document.querySelectorAll('dialog[open] label.check')].find(l=>l.textContent.includes('求助')).classList.contains('hidden')`);
  await adminB.eval(`[...document.querySelectorAll('dialog[open] input, dialog[open] textarea')].forEach(i=>{ if(i.placeholder.includes('F-01')) i.value='F-01, 原始 challenge.gif'; if(i.placeholder.includes('哪些帧')) i.value='哪些帧的显示时长异常'; if(i.placeholder.includes('CSV')) i.value='含帧号和毫秒数的 CSV'; if(i.placeholder.includes('当前进度')) i.value='前 80 帧已整理'; })`);
  await adminB.eval(dom.click_text("dialog[open] button", "保存")); await sleep(600);
  await adminB.waitFor(`document.querySelector('#cardsBody').textContent.includes('前 80 帧已整理')`, 5000, "card rendered");
  assert("room: request_help checkbox hidden while active", helpHiddenActive === true);
  step("member1: work card saved and rendered", true);

  // focus heartbeat → POST /work-card/heartbeat fires
  await adminB.eval(`window.dispatchEvent(new Event('focus'))`); await sleep(500);
  const hb = await adminB.eval(`performance.getEntriesByType('resource').some(e=>e.name.includes('/work-card/heartbeat'))`);
  assert("room: window focus sends a card heartbeat", hb === true);
  step("room: focus heartbeat", true);

  // blocked + request_help in one save, then back to active
  await adminB.eval(dom.click_text("#view button", "我的工作卡")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "card dialog 2");
  await adminB.eval(`(()=>{const d=document.querySelector('dialog[open]'); const sel=d.querySelector('select'); sel.value='blocked'; sel.dispatchEvent(new Event('change')); [...d.querySelectorAll('textarea')].forEach(t=>t.value='缺 F-99 配套文件\\n前 80 帧已整理'); })()`);
  const helpShown = await adminB.eval(`![...document.querySelectorAll('dialog[open] label.check')].find(l=>l.textContent.includes('求助')).classList.contains('hidden')`);
  const helpChecked = await adminB.eval(`[...document.querySelectorAll('dialog[open] label.check')].find(l=>l.textContent.includes('求助')).querySelector('input').checked`);
  await adminB.eval(dom.click_text("dialog[open] button", "保存")); await sleep(700);
  await adminB.waitFor(`document.querySelector('#helpBody').textContent.includes('缺 F-99 配套文件')`, 5000, "auto help request listed");
  assert("room: blocked card shows+checks the help checkbox and files the request", helpShown && helpChecked);
  await adminB.eval(dom.click_text("#view button", "我的工作卡")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "card dialog 3");
  await adminB.eval(`(()=>{const d=document.querySelector('dialog[open]'); const sel=d.querySelector('select'); sel.value='active'; sel.dispatchEvent(new Event('change')); [...d.querySelectorAll('textarea')].forEach(t=>t.value='前 80 帧已整理'); })()`);
  await adminB.eval(dom.click_text("dialog[open] button", "保存")); await sleep(600);
  step("room: request_help filed with the blocked card", true);

  // card history: ≥3 versions with change markers
  await adminB.eval(dom.click("#cardsBody button[title*='历次版本']")); await sleep(500);
  await adminB.waitFor(`document.querySelectorAll('dialog[open] .wcard').length>=3`, 4000, "history versions");
  const hist = await adminB.eval(`({n:document.querySelectorAll('dialog[open] .wcard').length, changed:document.querySelectorAll('dialog[open] dd.changed, dialog[open] .status.changed').length})`);
  assert("room: card history lists versions and marks changes", hist.n >= 3 && hist.changed >= 2, JSON.stringify(hist));
  await adminB.eval(dom.click_text("dialog[open] button", "关闭")); await sleep(200);
  step("room: card history dialog", true);

  // entry with @member2 (display name = username)
  await adminB.eval(`document.querySelector('#composerText').value='@${u2} 帮我核对 F-09 第 14 行'`);
  await adminB.eval(dom.click_text("#composer button", "发布")); await sleep(600);
  await adminB.waitFor(`document.querySelector('#entriesBody').textContent.includes('帮我核对')`, 5000, "entry rendered");
  assert("member1: @mention highlighted", await adminB.eval(`!!document.querySelector('#entriesBody .mention')`));
  step("member1: publish entry with @mention", true);

  // create agents → tokens; view agent inbox; revoke the second and verify 401
  await adminB.eval(`location.hash='#/agents'`); await sleep(400);
  await adminB.eval(dom.click_text("#view button", "新建 Agent")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "agent dialog");
  await adminB.eval(`document.querySelector('dialog[open] input').value='recon'`);
  await adminB.eval(dom.click_text("dialog[open] button", "创建")); await sleep(600);
  await adminB.waitFor(`document.querySelector('dialog[open] .token-reveal')`, 5000, "token reveal");
  const token = await adminB.eval(`document.querySelector('dialog[open] .token-reveal').textContent`);
  assert("member1: agent token revealed", token.startsWith("actfbb_") && token.length === 71, token.slice(0, 8) + "…");
  await adminB.eval(dom.click_text("dialog[open] button", "我已保存")); await sleep(200);
  assert("member1: agents table lists recon", await adminB.eval(`document.querySelector('#view').textContent.includes('烟测员/recon')`));
  await adminB.eval(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='recon').querySelector('button[title*="只读"]').click()`); await sleep(500);
  await adminB.waitFor(`/未读 0/.test(document.querySelector('dialog[open]').textContent)`, 4000, "agent inbox dialog");
  step("member1: agent inbox dialog (empty, read-only)", true);
  await adminB.eval(dom.click_text("dialog[open] button", "关闭")); await sleep(200);
  await adminB.eval(dom.click_text("#view button", "新建 Agent")); await sleep(200);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "agent dialog 2");
  await adminB.eval(`document.querySelector('dialog[open] input').value='tmp'`);
  await adminB.eval(dom.click_text("dialog[open] button", "创建")); await sleep(600);
  await adminB.waitFor(`document.querySelector('dialog[open] .token-reveal')`, 5000, "token reveal 2");
  const token2 = await adminB.eval(`document.querySelector('dialog[open] .token-reveal').textContent`);
  await adminB.eval(dom.click_text("dialog[open] button", "我已保存")); await sleep(200);
  const liveBefore = await adminB.eval(`fetch('/api/me',{headers:{Authorization:'Bearer '+${JSON.stringify(token2)}}}).then(r=>r.status)`);
  await adminB.eval(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='tmp').querySelector('button.danger').click()`); await sleep(300);
  await adminB.waitFor(dom.visible("dialog[open]"), 3000, "revoke confirm");
  await adminB.eval(dom.click_text("dialog[open] button", "确定")); await sleep(600);
  await adminB.waitFor(`[...document.querySelectorAll('#view tbody tr')].find(tr=>tr.children[0].textContent==='tmp').textContent.includes('已撤销')`, 4000, "revoked tag");
  const liveAfter = await adminB.eval(`fetch('/api/me',{headers:{Authorization:'Bearer '+${JSON.stringify(token2)}}}).then(r=>r.status)`);
  assert("member1: revoked agent token is rejected with 401", liveBefore === 200 && liveAfter === 401, `${liveBefore} → ${liveAfter}`);
  step("member1: revoke agent via confirm dialog", true);
  await adminB.goto(roomURL); await adminB.waitFor(dom.visible("#entriesBody"), 6000, "member1 back in room");

  // member 2 in a second browser (password was set by the admin)
  console.log("Member 2 browser:");
  await login(m2B, u2, p2);
  await m2B.waitFor(`document.querySelector('#bellBadge') && !document.querySelector('#bellBadge').classList.contains('hidden')`, 8000, "m2 unread badge");
  const m2badge = await m2B.eval(dom.text("#bellBadge"));
  // announcement + @mention + the broadcast help_request from m1's blocked card
  assert("member2: inbox badge = 3 (announcement + @mention + broadcast help)", m2badge === "3", "badge=" + m2badge);
  await m2B.eval(`document.querySelector('.room-card').click()`); await sleep(500);
  await m2B.waitFor(dom.visible("#entriesBody"), 6000, "m2 room page");
  assert("member2: sees member1's card", await m2B.eval(`document.querySelector('#cardsBody').textContent.includes('前 80 帧已整理')`));
  assert("member2: sees member1's entry", await m2B.eval(`document.querySelector('#entriesBody').textContent.includes('帮我核对')`));
  assert("member2: sees F-01 with 2 versions", await m2B.eval(`document.querySelector('#artsBody').textContent.includes('2 版')`));
  assert("member2: online pill counts 2", (await adminB.eval(`document.querySelector('#view .page-head').textContent`)).includes("2 在线"), await adminB.eval(`document.querySelector('#view .page-head').textContent`));

  // m2 replies → m1 badge via SSE (m1 in the room; me-stream wake)
  const badgeBefore = Number(await adminB.eval(dom.text("#bellBadge")));
  await m2B.eval(`[...document.querySelectorAll('#entriesBody .entry-foot button')].find(b=>b.textContent.trim()==='回复').click()`); await sleep(200);
  await m2B.eval(`document.querySelector('#composerText').value='行号差 1，是工具的 off-by-one'`);
  await m2B.eval(dom.click_text("#composer button", "发布")); await sleep(600);
  await m2B.waitFor(`document.querySelector('#entriesBody').textContent.includes('off-by-one')`, 5000, "m2 reply rendered");
  await adminB.waitFor(dom.text("#bellBadge") + `===${JSON.stringify(String(badgeBefore + 1))}`, 8000, "m1 badge +1 via SSE");
  step("member1: badge updated live via SSE after m2's reply", true, (await adminB.eval(dom.text("#bellBadge"))) + " (was " + badgeBefore + ")");

  // m1 opens inbox drawer: single 已读, then 已处理, then 全部已读
  await adminB.eval(dom.click("#bellBtn")); await sleep(300);
  await adminB.waitFor(dom.visible(".drawer"), 3000, "inbox drawer");
  const items = await adminB.eval(`[...document.querySelectorAll('.inbox-item')].map(n=>n.querySelector('.tag').textContent)`);
  assert("member1: inbox lists items", items.length >= 2, JSON.stringify(items));
  const unreadA = Number(await adminB.eval(dom.text("#bellBadge")));
  await adminB.eval(`[...document.querySelectorAll('.drawer .inbox-item.unread button')].find(b=>b.textContent.trim()==='已读').click()`); await sleep(500);
  await adminB.waitFor(dom.text("#bellBadge") + `===${JSON.stringify(String(unreadA - 1))}`, 4000, "badge after 已读");
  step("member1: single 已读 decreases unread", true);
  await adminB.eval(dom.click_text(".drawer button", "已处理")); await sleep(400);
  await adminB.eval(dom.click_text(".drawer button", "全部已读")); await sleep(500);
  await adminB.waitFor(`document.querySelector('#bellBadge').classList.contains('hidden')`, 4000, "badge hidden after read_all");
  const stillOpen = await adminB.eval(`[...document.querySelectorAll('.drawer .inbox-item')].some(n=>!n.classList.contains('handled'))`);
  assert("member1: 全部已读 clears the badge without marking handled", stillOpen === true);
  step("member1: 全部已读", true);
  await adminB.eval(dom.click_text(".drawer button", "×")); await sleep(200);

  // help request from m2 without @ → m1 gets it (broadcast)
  await m2B.eval(`document.querySelector('#composer select').value='help_request'; document.querySelector('#composer select').dispatchEvent(new Event('change'))`); await sleep(200);
  await m2B.eval(`document.querySelector('#composerText').value='谁来帮我看看 GIF 第 90 帧'`);
  await m2B.eval(dom.click_text("#composer button", "发布")); await sleep(600);
  await m2B.waitFor(`document.querySelector('#helpBody').textContent.includes('第 90 帧')`, 5000, "help rendered for m2");
  await adminB.waitFor(dom.visible("#entriesBody"), 6000, "m1 still in room");
  await adminB.waitFor(`[...document.querySelectorAll('#helpBody .help')].some(h=>h.textContent.includes('第 90 帧')&&!h.classList.contains('claimed'))`, 8000, "help appears live for m1");
  step("member1: help request appears live (room SSE)", true);
  await adminB.eval(`[...document.querySelectorAll('#helpBody .help')].find(h=>h.textContent.includes('第 90 帧')).querySelector('button.primary').click()`); await sleep(500);
  await m2B.waitFor(`[...document.querySelectorAll('#entriesBody .entry')].some(e=>e.textContent.includes('第 90 帧')&&e.textContent.includes('认领：'))`, 8000, "m2 sees claim live");
  step("help: claim visible to requester live", true);

  // outline: seed >500 entries via fetch, reload the room, older threads appear as an outline; 拉取 fetches one
  const seeded = await adminB.eval(`(async()=>{let n=0; for(let i=0;i<520;i++){ const r=await fetch('/api/rooms/${roomID}/entries',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({request_id:'seed-'+i,kind:'note',body:'灌水 '+i})}); if(r.ok) n++; } return n;})()`, 60000);
  assert("outline: seeded 520 entries", seeded === 520, String(seeded));
  await adminB.goto(BASE + "/#/home"); await sleep(400);
  await adminB.goto(roomURL); await adminB.waitFor(dom.visible("#entriesBody"), 6000, "room after seed");
  const sum = await adminB.eval(`document.querySelector('.history-outline summary')?.textContent||''`);
  const m = sum.match(/更早的 (\d+) 个线程/);
  assert("outline: older threads summarized", !!m && Number(m[1]) > 0, sum);
  const rows = await adminB.eval(`document.querySelectorAll('.outline-row').length`);
  assert("outline rows == summary count", rows === Number(m[1]), `${rows} / ${m[1]}`);
  const threadsBefore = await adminB.eval(`document.querySelectorAll('#entriesBody .thread').length`);
  await adminB.eval(`document.querySelector('.outline-row button').click()`);
  await adminB.waitFor(`document.querySelector('.outline-row').classList.contains('loaded')`, 5000, "thread loaded");
  const threadsAfter = await adminB.eval(`document.querySelectorAll('#entriesBody .thread').length`);
  assert("outline: 拉取 inserts the old thread", threadsAfter === threadsBefore + 1, `${threadsBefore} → ${threadsAfter}`);
  step("room: outline of older threads + 拉取", true);

  ok = true;
} catch (e) {
  console.error("\nFAILED:", e.message);
} finally {
  await adminB.close(); await m2B.close();
  // Chrome logs the expected unauthenticated /api/me probe on first boot as an
  // error ("401 (Unauthorized)" on HTTP/1.1, "401 ()" on HTTP/2); ignore it.
  // Intentional failures the scenario provokes: disabled-account login (403),
  // archived-competition account generation (400).
  const real = consoleErrors.filter((e) => !/favicon|ERR_BLOCKED_BY_CLIENT|401 \([^)]*\) http[^ ]*\/api\/me$|ERR_CERT|ignore-certificate-errors|Allowing insecure|403 \(Forbidden\) http[^ ]*\/api\/auth\/login$|400 \(Bad Request\) http[^ ]*\/api\/admin\/competitions\/\d+\/accounts$/.test(e));
  console.log("\nConsole errors/warnings:", real.length);
  real.slice(0, 10).forEach((e) => console.log("  " + e));
  const failed = results.filter((r) => !r.ok).length;
  console.log(`\n${ok && real.length === 0 ? "PASS" : "FAIL"}: ${results.length - failed}/${results.length} steps`);
  process.exit(ok && real.length === 0 ? 0 : 1);
}
