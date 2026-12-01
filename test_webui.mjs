// Dev-only smoke test for module/webroot/index.html (needs node, not shipped).
//
//   node test_webui.mjs
//
// It runs the panel's inline script against a minimal DOM stub and checks the
// status dot, the button states and the info card for every effective state the
// control plane can report — including the stale "running" with no process that
// used to read as "starting" forever. It also covers the log panel: the copy
// button, a failed ctl.sh call that must not report success, and the scroll
// position a reader would otherwise lose every five seconds.
import fs from "node:fs";
import vm from "node:vm";

const html = fs.readFileSync("module/webroot/index.html", "utf8");
const js = html.match(/<script>([\s\S]*?)<\/script>/)[1];

function makeEl(id) {
  return {
    id,
    _text: "",
    value: "",
    className: "",
    hidden: false,
    disabled: false,
    innerHTML: "",
    children: [],
    style: {},
    scrollTop: 0,
    scrollHeight: 0,
    clientHeight: 200,
    classList: { add() {}, remove() {}, contains: () => false },
    appendChild(n) { this.children.push(n); },
    removeChild(n) {
      const i = this.children.indexOf(n);
      if (i >= 0) this.children.splice(i, 1);
    },
    addEventListener() {},
    setAttribute() {},
    select() {},
    setSelectionRange() {},
    getBoundingClientRect() { return { height: 600 }; },
    get textContent() { return this._text; },
    set textContent(v) { this._text = String(v); }
  };
}

const baseRuntime = {
  pid: 4242, version: "2.2", alias: "手机", fingerprint: "abcdef0123456789abcdef",
  port: 53317, protocol: "https", device_model: "Redmi",
  download_dir: "/data/media/0/Download/LocalSend",
  mirroring: true, yielding: false, serving: true, app_running: false,
  uptime_seconds: 3661, updated: "2026-12-01T17:40:00+08:00"
};

async function render(state, lang, opts = {}) {
  const standby = state.effective === "standby";
  const runtime = state.runtime === null ? null : Object.assign({}, baseRuntime, {
    yielding: standby, serving: !standby, app_running: standby
  });
  const payload = JSON.stringify({
    state: state.state,
    effective: state.effective,
    daemon_pid: state.daemon_pid,
    daemons: state.daemon_pid ? 1 : 0,
    supervisor_pid: state.supervisor_pid,
    supervised: state.supervisor_pid > 0,
    log: "/data/local/tmp/localsend-daemon.log",
    runtime
  });

  const els = new Map();
  const doc = {
    hidden: false,
    body: makeEl("body"),
    getElementById(id) { if (!els.has(id)) els.set(id, makeEl(id)); return els.get(id); },
    createElement(tag) { return makeEl(tag); },
    createRange() { return { selectNodeContents() {} }; },
    execCommand(cmd) { (opts.execCommands || (opts.execCommands = [])).push(cmd); return opts.execCommandResult !== false; },
    addEventListener() {}
  };
  const calls = [];
  const sandbox = {
    console,
    setTimeout: (fn) => { fn(); return 0; },
    clearTimeout() {},
    setInterval: () => 0,
    document: doc,
    navigator: { language: lang },
    getSelection: () => ({ removeAllRanges() {}, addRange() {} }),
    location: { pathname: "/data/adb/modules/localsend_daemon/webroot/index.html" }
  };
  sandbox.window = sandbox;
  sandbox.window.getSelection = sandbox.getSelection;
  sandbox.window.ksu = {
    exec(cmd) {
      calls.push(cmd);
      if (cmd.includes("status --json")) return { errno: 0, stdout: payload + "\n" };
      if (cmd.includes("logs")) return { errno: 0, stdout: opts.logText === undefined ? "line1\nline2\n" : opts.logText };
      if (opts.failCommands && opts.failCommands.some((k) => cmd.includes(k))) {
        return { errno: 2, stdout: "", stderr: "ctl: cannot start the daemon" };
      }
      return { errno: 0, stdout: "" };
    }
  };
  vm.createContext(sandbox);
  vm.runInContext(js, sandbox, { filename: "index.html" });
  await new Promise((r) => setImmediate(r));
  // get() creates the element on demand, exactly like the panel's own $(id).
  return { els: { get: (id) => doc.getElementById(id) }, calls, run: (code) => vm.runInContext(code, sandbox) };
}

const cases = [
  { name: "running",  state: "running", effective: "running",  daemon_pid: 4242, supervisor_pid: 4240, cls: "s-ok",   zh: "运行中",           en: "Running",                  banner: false, start: false, stop: true },
  { name: "stopped",  state: "stopped", effective: "stopped",  daemon_pid: 0,    supervisor_pid: 0,    cls: "s-bad",  zh: "已停止",           en: "Stopped",                  banner: false, start: true,  stop: false },
  { name: "standby",  state: "running", effective: "standby",  daemon_pid: 4242, supervisor_pid: 4240, cls: "s-warn", zh: "让位给官方 App",    en: "Standing by for the app",  banner: false, start: false, stop: true },
  { name: "starting", state: "running", effective: "starting", daemon_pid: 0,    supervisor_pid: 4240, cls: "s-warn", zh: "启动中…",          en: "Starting…",                banner: false, start: false, stop: true },
  { name: "error",    state: "running", effective: "error",    daemon_pid: 0,    supervisor_pid: 0,    cls: "s-bad",  zh: "未运行（状态异常）", en: "Not running (stale state)", banner: true,  start: true,  stop: false }
];

let fails = 0;

for (const lang of ["zh-CN", "en-US"]) {
  const wantZh = lang.startsWith("zh");
  for (const c of cases) {
    const { els, calls } = await render(c, lang);
    const problems = [];
    const text = els.get("statusText").textContent;
    const cls = els.get("status").className;
    const want = wantZh ? c.zh : c.en;

    if (text !== want) problems.push(`status text "${text}" != "${want}"`);
    if (!cls.includes(c.cls)) problems.push(`status class "${cls}" missing ${c.cls}`);
    if (!els.get("subtitleText").textContent) problems.push("subtitle empty");
    if (els.get("banner").hidden !== !c.banner) problems.push(`banner hidden=${els.get("banner").hidden}, want ${!c.banner}`);
    if (els.get("btnStart").disabled !== !c.start) problems.push(`btnStart disabled=${els.get("btnStart").disabled}`);
    if (els.get("btnStop").disabled !== !c.stop) problems.push(`btnStop disabled=${els.get("btnStop").disabled}`);
    if (!calls.some((x) => x.includes("status --json"))) problems.push("never queried status");

    const info = els.get("info").children.map((n) => n.textContent);
    if (c.effective === "running" || c.effective === "standby") {
      if (!info.includes("53317")) problems.push("port missing");
      if (!info.includes("Redmi")) problems.push("model missing");
    }

    if (problems.length) {
      console.error(`FAIL ${lang}/${c.name}: ${problems.join("; ")}`);
      fails++;
    } else {
      console.log(`PASS ${lang}/${c.name}`);
    }
  }
}

// A ctl.sh call that exits non-zero must show up as a failure, not as "Done".
{
  const lang = "zh-CN";
  const { els } = await render(cases[1], lang, { failCommands: ["ctl.sh start"] });
  const problems = [];
  els.get("btnStart").onclick();
  await new Promise((r) => setImmediate(r));
  const toast = els.get("toast").textContent;
  if (toast !== "执行失败") problems.push(`toast "${toast}" != "执行失败"`);
  if (els.get("banner").hidden) problems.push("no banner explaining the failed command");
  else if (!els.get("banner").innerHTML.includes("cannot start the daemon")) problems.push("banner does not carry ctl.sh output");
  if (problems.length) { console.error(`FAIL act/failure: ${problems.join("; ")}`); fails++; }
  else console.log("PASS act/failure");
}

// The same call succeeding still reads as done.
{
  const { els } = await render(cases[1], "zh-CN");
  els.get("btnStart").onclick();
  await new Promise((r) => setImmediate(r));
  const toast = els.get("toast").textContent;
  if (toast !== "已执行") { console.error(`FAIL act/success: toast "${toast}"`); fails++; }
  else console.log("PASS act/success");
}

// Copying the log: the clipboard API is missing in the stub, so the textarea
// fallback has to run and the textarea has to leave the DOM again.
{
  const { els, calls } = await render(cases[0], "zh-CN", { logText: "register from \"电脑\"\n" });
  els.get("btnLog").onclick();          // show the log -> loadLog()
  await new Promise((r) => setImmediate(r));
  const before = els.get("toast").textContent;
  els.get("btnCopy").onclick();
  await new Promise((r) => setImmediate(r));
  const problems = [];
  if (!calls.some((x) => x.includes("logs"))) problems.push("log was never loaded");
  if (before === "日志已复制") problems.push("copy reported before the click");
  if (els.get("toast").textContent !== "日志已复制") problems.push(`toast "${els.get("toast").textContent}" != "日志已复制"`);
  if (els.get("log").textContent.indexOf("register from") < 0) problems.push("log text missing in the panel");
  if (problems.length) { console.error(`FAIL copy/log: ${problems.join("; ")}`); fails++; }
  else console.log("PASS copy/log");
}

// When every copy route fails the user must be told, and the text selected for
// a manual long-press copy.
{
  const { els } = await render(cases[0], "zh-CN", { logText: "line1\n", execCommandResult: false });
  els.get("btnLog").onclick();
  await new Promise((r) => setImmediate(r));
  els.get("btnCopy").onclick();
  await new Promise((r) => setImmediate(r));
  const toast = els.get("toast").textContent;
  if (toast.indexOf("复制失败") !== 0) { console.error(`FAIL copy/fail: toast "${toast}"`); fails++; }
  else console.log("PASS copy/fail");
}

// Copying while the log is collapsed must fetch fresh lines instead of copying
// the placeholder dash.
{
  const { els, calls } = await render(cases[0], "en-US", { logText: "fresh line\n" });
  const initial = els.get("log").textContent;
  if (initial !== "" && initial !== "—") { console.error(`FAIL copy/collapsed: unexpected initial log text "${initial}"`); fails++; }
  els.get("btnCopy").onclick();
  await new Promise((r) => setImmediate(r));
  const problems = [];
  if (!calls.some((x) => x.includes("logs 200"))) problems.push("collapsed copy did not fetch 200 lines");
  if (els.get("toast").textContent !== "Log copied") problems.push(`toast "${els.get("toast").textContent}"`);
  if (problems.length) { console.error(`FAIL copy/collapsed: ${problems.join("; ")}`); fails++; }
  else console.log("PASS copy/collapsed");
}

// An empty log is reported as empty, never as "copied".
{
  const { els } = await render(cases[0], "zh-CN", { logText: "   \n" });
  els.get("btnCopy").onclick();
  await new Promise((r) => setImmediate(r));
  const toast = els.get("toast").textContent;
  if (toast !== "日志是空的") { console.error(`FAIL copy/empty: toast "${toast}"`); fails++; }
  else console.log("PASS copy/empty");
}

// Reading the log must not yank the scroll position back to the bottom.
{
  const { els } = await render(cases[0], "zh-CN", { logText: "a\nb\n" });
  const pre = els.get("log");
  els.get("btnLog").onclick();
  await new Promise((r) => setImmediate(r));
  pre.scrollHeight = 2000;
  pre.scrollTop = 100;                  // reader scrolled up
  els.get("btnRefresh").onclick();      // triggers loadLog with new text
  await new Promise((r) => setImmediate(r));
  if (pre.scrollTop !== 100) { console.error(`FAIL scroll/sticky: scrollTop moved to ${pre.scrollTop}`); fails++; }
  else console.log("PASS scroll/sticky");
}

// The dot has to lead the subtitle line (it replaces the old corner pill).
const markup = [
  ['<span class="status" id="status">', "status span present in the subtitle"],
  ['id="subtitleText"', "subtitle text node present"],
  ['id="btnCopy"', "copy button present"]
];
for (const [needle, label] of markup) {
  if (!html.includes(needle)) { console.error(`FAIL markup: ${label}`); fails++; }
}
if (html.includes("pillText")) { console.error("FAIL markup: old pill is still in the file"); fails++; }

if (fails) {
  console.error(`${fails} webui check(s) failed`);
  process.exit(1);
}
console.log("WEBUI-OK");
