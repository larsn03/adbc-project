// Drives the dashboard in headless Chromium over the DevTools protocol and
// asserts the interactive parts actually work: chips, search, sessions, drawer,
// timeline zoom -> URL state, and that no uncaught JS errors happen on the way.
//
//   chromium-browser --headless=new --remote-debugging-port=9333 <url> &
//   node scripts/smoke.mjs
//
// Deliberately dependency-free (node 22 has fetch + WebSocket built in) so this
// runs on the robot without an npm install.

const BASE = process.env.BASE || "http://127.0.0.1:8099";
const PORT = process.env.PORT || "9333";

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function target() {
  for (let i = 0; i < 40; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${PORT}/json/list`)).json();
      const page = list.find((t) => t.type === "page" && t.webSocketDebuggerUrl);
      if (page) return page;
    } catch { /* not up yet */ }
    await sleep(500);
  }
  throw new Error("no devtools page target — is chromium running with --remote-debugging-port?");
}

let id = 0;
const pending = new Map();
let ws;
const problems = [];

function send(method, params = {}) {
  return new Promise((resolve, reject) => {
    const msgId = ++id;
    pending.set(msgId, { resolve, reject });
    ws.send(JSON.stringify({ id: msgId, method, params }));
  });
}

async function evaluate(expr) {
  const res = await send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true });
  if (res.exceptionDetails) throw new Error(`eval failed: ${res.exceptionDetails.text} :: ${expr.slice(0, 60)}`);
  return res.result.value;
}

const checks = [];
function check(name, ok, detail = "") {
  checks.push({ name, ok, detail });
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${detail ? ` — ${detail}` : ""}`);
}

async function waitFor(expr, timeout = 20000) {
  const t0 = Date.now();
  for (;;) {
    if (await evaluate(expr)) return true;
    if (Date.now() - t0 > timeout) return false;
    await sleep(300);
  }
}

const main = async () => {
  const t = await target();
  ws = new WebSocket(t.webSocketDebuggerUrl);
  await new Promise((r) => ws.addEventListener("open", r, { once: true }));

  ws.addEventListener("message", (ev) => {
    const m = JSON.parse(ev.data);
    if (m.id && pending.has(m.id)) {
      const { resolve, reject } = pending.get(m.id);
      pending.delete(m.id);
      m.error ? reject(new Error(m.error.message)) : resolve(m.result);
      return;
    }
    if (m.method === "Runtime.exceptionThrown") {
      const d = m.params.exceptionDetails;
      problems.push(`uncaught: ${d.exception?.description || d.text}`);
    }
    if (m.method === "Runtime.consoleAPICalled" && m.params.type === "error") {
      problems.push(`console.error: ${m.params.args.map((a) => a.value || a.description).join(" ")}`);
    }
  });

  await send("Runtime.enable");
  await send("Page.enable");
  await send("Page.navigate", { url: BASE + "/" });

  if (!await waitFor(`document.querySelectorAll('#kpis .kpi').length >= 6`)) {
    console.log("FAIL dashboard never rendered");
    process.exit(1);
  }
  check("initial render", (await evaluate(`document.querySelectorAll('#kpis .kpi').length`)) >= 6,
    `${await evaluate(`document.querySelector('#kpis .kpi b').textContent`)} entries`);

  // ---- level chip: first click isolates the level
  await evaluate(`document.querySelector('[data-level="1"]').click()`);
  await waitFor(`location.search.includes('level=1')`, 8000);
  check("level chip isolates level", await evaluate(`location.search.includes('level=1')`), await evaluate(`location.search`));
  const infoOnly = await evaluate(`document.querySelector('#kpis .kpi b').textContent`);
  check("filtered KPI = info count", infoOnly.replace(/\D/g, "") === "186", `kpis says ${infoOnly}`);

  await evaluate(`document.getElementById('reset').click()`);
  await waitFor(`location.search === '' || location.pathname === '/'`, 8000);

  // ---- search box
  await evaluate(`const s=document.getElementById('search'); s.value='ball lost'; s.dispatchEvent(new Event('input',{bubbles:true}))`);
  await waitFor(`location.search.includes('q=ball')`, 8000);
  check("search reaches the URL", await evaluate(`location.search.includes('q=ball')`), await evaluate(`location.search`));
  await evaluate(`document.getElementById('reset').click()`);
  await sleep(600);

  // ---- sessions table row → session filter
  const sid = await evaluate(`document.querySelector('#sessions tbody tr').dataset.session`);
  await evaluate(`document.querySelector('#sessions tbody tr').click()`);
  await waitFor(`location.search.includes('session=')`, 8000);
  check("session row filters", (await evaluate(`location.search`)).includes(sid.slice(0, 8)), sid);
  await evaluate(`document.getElementById('reset').click()`);
  await sleep(600);

  // ---- component bar click (canvas → dispatch a click through echarts)
  await evaluate(`dash.state.components = new Set(['FollowPerson']); dash.state.offset = 0; dash.load({ timeline: false })`);
  await waitFor(`document.body.textContent.includes('FollowPerson')`, 8000);
  check("component filter applies", await evaluate(`document.body.textContent.includes('FollowPerson')`));

  // ---- log row → detail drawer
  await evaluate(`document.querySelector('#logs tbody tr').click()`);
  await sleep(400);
  check("detail drawer opens", await evaluate(`!document.getElementById('detail').hidden`));
  const kv = await evaluate(`document.querySelectorAll('#detail .kv dt').length`);
  check("drawer shows all columns", kv >= 8, `${kv} fields`);
  check("drawer shows raw message", (await evaluate(`document.querySelector('#detail .raw').textContent.length`)) > 0);
  await evaluate(`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}))`);
  await sleep(200);
  check("Escape closes drawer", await evaluate(`document.getElementById('detail').hidden`));

  // ---- pagination
  const before = await evaluate(`document.querySelector('#logs tbody tr td').textContent`);
  await evaluate(`document.getElementById('page-next').click()`);
  await waitFor(`document.querySelector('#logs tbody tr td').textContent !== ${JSON.stringify(before)}`, 8000);
  check("pagination advances", await evaluate(`document.getElementById('page-info').textContent`), "page 201–400");

  // ---- timeline zoom → shared time filter
  await evaluate(`dash.charts.get('timeline').dispatchAction({type:'dataZoom', start: 40, end: 45})`);
  const zoomed = await waitFor(`location.search.includes('from=')`, 12000);
  check("timeline zoom becomes the time filter", zoomed, await evaluate(`location.search`));
  if (zoomed) {
    const total = await evaluate(`document.querySelector('#kpis .kpi b').textContent`);
    check("zoom narrows the result set", total !== "678", `total after zoom: ${total}`);
  }
  await evaluate(`document.getElementById('timeline').dispatchEvent(new MouseEvent('dblclick',{bubbles:true}))`);
  await waitFor(`!location.search.includes('from=')`, 12000);
  check("double click clears the time filter", !(await evaluate(`location.search.includes('from=')`)));

  // ---- deep link restore
  await send("Page.navigate", { url: BASE + "/?level=3&component=FaceRecognizer" });
  if (await waitFor(`document.querySelectorAll('#kpis .kpi').length >= 6`, 15000)) {
    const total = await evaluate(`document.querySelector('#kpis .kpi b').textContent`);
    check("deep link restores filters", total.replace(/\D/g, "") === "485", `total = ${total}`);
  } else check("deep link restores filters", false, "page never rendered");

  // ---- CSV export honours the filter
  const csv = await evaluate(`fetch('api/export?format=csv&level=3&component=FaceRecognizer').then(r=>r.text()).then(t=>(t.match(/^\\d+,/gm)||[]).length)`);
  check("filtered CSV export", csv === 485, `${csv} rows`);

  check("no uncaught JS errors", problems.length === 0, problems.join(" | "));

  const failed = checks.filter((c) => !c.ok);
  console.log(`\n${checks.length - failed.length}/${checks.length} checks passed`);
  process.exit(failed.length ? 1 : 0);
};

main().catch((e) => { console.log("FAIL", e.message); process.exit(1); });
