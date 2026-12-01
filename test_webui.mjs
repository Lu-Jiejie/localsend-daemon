// Dev-only smoke test for module/webroot/index.html (needs node, not shipped).
//
//   node test_webui.mjs
//
// It runs the panel's inline script against a minimal DOM stub and checks the
// status dot, the button states and the info card for every effective state the
// control plane can report — including the stale "running" with no process that
// used to read as "starting" forever.
import fs from "node:fs";
import vm from "node:vm";

const html = fs.readFileSync("module/webroot/index.html", "utf8");
const js = html.match(/<script>([\s\S]*?)<\/script>/)[1];

function makeEl(id) {
  return {
    id,
    _text: "",
    className: "",
    hidden: false,
    disabled: false,
    innerHTML: "",
    children: [],
    style: {},
    classList: { add() {}, remove() {}, contains: () => false },
    appendChild(n) { this.children.push(n); },
    addEventListener() {},
    get textContent() { return this._text; },
    set textContent(v) { this._text = String(v); },
    scrollTop: 0,
    scrollHeight: 0
  };
}

async function render(state, lang) {
  const standby = state.effective === "standby";
  const runtime = state.runtime === null ? null : {
    pid: 4242, version: "2.2", alias: "手机", fingerprint: "abcdef0123456789abcdef",
    port: 53317, protocol: "https", device_model: "Redmi",
    download_dir: "/data/media/0/Download/LocalSend",
    mirroring: true, yielding: standby, serving: !standby, app_running: standby,
    uptime_seconds: 3661, updated: "2026-12-01T17:40:00+08:00"
  };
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
    getElementById(id) { if (!els.has(id)) els.set(id, makeEl(id)); return els.get(id); },
    createElement(tag) { return makeEl(tag); },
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
    location: { pathname: "/data/adb/modules/localsend_daemon/webroot/index.html" }
  };
  sandbox.window = sandbox;
  sandbox.window.ksu = {
    exec(cmd) {
      calls.push(cmd);
      if (cmd.includes("status --json")) return { errno: 0, stdout: payload + "\n" };
      if (cmd.includes("logs")) return { errno: 0, stdout: "line1\nline2\n" };
      return { errno: 0, stdout: "" };
    }
  };
  vm.createContext(sandbox);
  vm.runInContext(js, sandbox, { filename: "index.html" });
  await new Promise((r) => setImmediate(r));
  return { els, calls };
}

const cases = [
  { name: "running",  state: "running", effective: "running",  daemon_pid: 4242, supervisor_pid: 4240, cls: "s-ok",   zh: "运行中",           en: "Running",                    banner: false, start: false, stop: true },
  { name: "stopped",  state: "stopped", effective: "stopped",  daemon_pid: 0,    supervisor_pid: 0,    cls: "s-bad",  zh: "已停止",           en: "Stopped",                    banner: false, start: true,  stop: false },
  { name: "standby",  state: "running", effective: "standby",  daemon_pid: 4242, supervisor_pid: 4240, cls: "s-warn", zh: "让位给官方 App",    en: "Standing by for the app",    banner: false, start: false, stop: true },
  { name: "starting", state: "running", effective: "starting", daemon_pid: 0,    supervisor_pid: 4240, cls: "s-warn", zh: "启动中…",          en: "Starting…",                  banner: false, start: false, stop: true },
  { name: "error",    state: "running", effective: "error",    daemon_pid: 0,    supervisor_pid: 0,    cls: "s-bad",  zh: "未运行（状态异常）", en: "Not running (stale state)",   banner: true,  start: true,  stop: false }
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

// The dot has to lead the subtitle line (it replaces the old corner pill).
const markup = [
  ['<span class="status" id="status">', "status span present in the subtitle"],
  ['id="subtitleText"', "subtitle text node present"]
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
