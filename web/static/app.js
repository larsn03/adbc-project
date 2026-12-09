// robo.db log analytics dashboard.
//
// Deliberately framework-free: ECharts + DOM is enough for a few thousand log
// lines, it needs no build step, and the whole thing ships inside the Go
// binary. If this grows into a multi-page app, port the render* functions to
// Svelte/React components and keep this file's `state` + `api` modules as they
// are — the API contract does not change.

/* ------------------------------------------------------------------ helpers */

const $ = (sel) => document.querySelector(sel);
const el = (id) => document.getElementById(id);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const nf = new Intl.NumberFormat();
const fmt = (n) => nf.format(Math.round(n ?? 0));
const pct = (x) => (x * 100).toFixed(x * 100 < 10 ? 1 : 0) + " %";
// Rates below ten per minute would round to a meaningless integer.
const rate = (x) => (x >= 10 ? fmt(Math.round(x)) : x.toFixed(1));

const timeFmt = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const dateTimeFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "2-digit", hour: "2-digit", minute: "2-digit" });
const fullFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" });

const fmtTime = (ms) => (ms ? timeFmt.format(new Date(ms)) : "–");
const fmtDateTime = (ms) => (ms ? dateTimeFmt.format(new Date(ms)) : "–");
const fmtFull = (ms) => (ms ? fullFmt.format(new Date(ms)) : "–");

function fmtDuration(sec) {
  if (!isFinite(sec) || sec <= 0) return "0 s";
  const units = [[3600, "h"], [60, "min"], [1, "s"]];
  let out = "", left = Math.round(sec);
  for (const [size, label] of units) {
    if (left >= size) {
      out += ` ${Math.floor(left / size)}${label}`;
      left %= size;
    }
  }
  return out.trim() || "0 s";
}

/* ------------------------------------------------------------------- theme */

const cssVar = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

function palette() {
  return {
    text: cssVar("--text"),
    dim: cssVar("--text-dim"),
    faint: cssVar("--text-faint"),
    border: cssVar("--border"),
    panel: cssVar("--bg-panel"),
    sunken: cssVar("--bg-sunken"),
    series: [cssVar("--series-1"), cssVar("--series-2"), cssVar("--series-3"),
      cssVar("--series-4"), cssVar("--series-5"), cssVar("--series-6")],
  };
}

// Level colouring is keyed by the *name* the Go server assigned, so remapping
// levels with -levels keeps the red/blue semantics.
function levelColor(name, idx = 0) {
  const p = palette();
  switch ((name || "").toLowerCase()) {
    case "trace": case "debug": return cssVar("--debug");
    case "info": case "information": return cssVar("--info");
    case "warn": case "warning": case "notice": return cssVar("--warn");
    case "error": return cssVar("--error");
    case "fatal": case "critical": case "panic": return cssVar("--fatal");
  }
  return p.series[idx % p.series.length];
}

function initTheme() {
  const stored = localStorage.getItem("theme");
  const prefersDark = matchMedia("(prefers-color-scheme: dark)").matches;
  document.documentElement.dataset.theme = stored || (prefersDark ? "dark" : "light");
  el("theme").addEventListener("click", () => {
    document.documentElement.dataset.theme =
      document.documentElement.dataset.theme === "dark" ? "light" : "dark";
    localStorage.setItem("theme", document.documentElement.dataset.theme);
    redraw();
  });
  matchMedia("(prefers-color-scheme: dark)").addEventListener?.("change", () => {
    if (!localStorage.getItem("theme")) { redraw(); }
  });
}

/* ------------------------------------------------------------------- state */

// One object holds every active filter. Each panel is a pure function of
// (state + the JSON the server returns for that state), which is what makes
// cross-filtering cheap to reason about.
const state = {
  levels: new Set(),        // raw level values; empty = all
  components: new Set(),
  sessions: new Set(),
  q: "",
  from: null,
  to: null,
  bucket: 0,
  offset: 0,
  limit: 200,
  order: "desc",
  levelOrder: [],
  levelNames: {},
  summary: null,
};

function levelName(level) {
  return state.levelNames[String(level)] || `level-${level}`;
}

function params(extra = {}) {
  const p = new URLSearchParams();
  for (const l of state.levels) p.append("level", l);
  if (state.components.size) p.append("component", [...state.components].join(","));
  if (state.sessions.size) p.append("session", [...state.sessions].join(","));
  if (state.q) p.set("q", state.q);
  if (state.from != null) p.set("from", state.from);
  if (state.to != null) p.set("to", state.to);
  for (const [k, v] of Object.entries(extra)) if (v != null) p.set(k, v);
  return p;
}

const hasFilters = () =>
  state.levels.size || state.components.size || state.sessions.size || state.q || state.from != null;

// The filter state lives in the URL query string, so a filtered view is a
// bookmarkable, shareable link ("look, this is the run that failed").
function readLocationState() {
  const p = new URLSearchParams(location.search);
  for (const v of p.getAll("level")) {
    const n = Number(v);
    if (Number.isFinite(n)) state.levels.add(n);
  }
  for (const v of p.getAll("component")) v.split(",").forEach((x) => x && state.components.add(x));
  for (const v of p.getAll("session")) v.split(",").forEach((x) => x && state.sessions.add(x));
  state.q = p.get("q") || "";
  if (p.has("from")) state.from = Number(p.get("from")) || null;
  if (p.has("to")) state.to = Number(p.get("to")) || null;
  if (state.q) el("search").value = state.q;
}

function syncLocation() {
  const qs = params().toString();
  history.replaceState(null, "", qs ? `?${qs}` : location.pathname);
}

async function api(path, extra) {
  const url = `api/${path}?${params(extra)}`;
  const res = await fetch(url, { headers: { accept: "application/json" } });
  if (!res.ok) {
    let msg = `${res.status}`;
    try { msg = (await res.json()).error || msg; } catch { /* keep status */ }
    throw new Error(`${path}: ${msg}`);
  }
  return res.json();
}

/* ------------------------------------------------------------------ charts */

const charts = new Map();

function chart(id) {
  let c = charts.get(id);
  if (!c) {
    const node = el(id);
    if (!node) return null;
    c = echarts.init(node, null, { renderer: "canvas" });
    charts.set(id, c);
    new ResizeObserver(() => c.resize()).observe(node);
  }
  return c;
}

function baseOption() {
  const p = palette();
  return {
    textStyle: { fontFamily: "system-ui, sans-serif", color: p.text, fontSize: 12 },
    color: p.series,
    animation: false,
    grid: { left: 8, right: 16, top: 28, bottom: 8, containLabel: true },
    tooltip: {
      trigger: "item",
      backgroundColor: p.panel,
      borderColor: p.border,
      textStyle: { color: p.text, fontSize: 12 },
      extraCssText: "box-shadow:0 6px 20px rgb(0 0 0/.18); border-radius:8px;",
    },
    legend: { textStyle: { color: p.dim }, top: 0, right: 0, icon: "circle", itemHeight: 8 },
    noDataOption: { textStyle: { color: p.faint } },
  };
}

function axisStyle(p) {
  return {
    axisLine: { lineStyle: { color: p.border } },
    axisTick: { show: false },
    axisLabel: { color: p.dim, fontSize: 11 },
    splitLine: { lineStyle: { color: p.border, opacity: .55 } },
  };
}

function showEmpty(id, what = "nothing matches the current filter") {
  const c = chart(id);
  const p = palette();
  c.setOption({ ...baseOption(), graphic: { type: "text", left: "center", top: "middle", style: { text: what, fill: p.faint, fontSize: 12 } }, xAxis: [], yAxis: [], series: [] }, true);
}

/* --------------------------------------------------------------------- api → ui */

function renderKPIs(s) {
  const worst = s.topError ? s.topError.template : null;
  const span = fmtDuration((s.toMs - s.fromMs) / 1000);
  const plural = (n, one, many) => `${fmt(n)} ${n === 1 ? one : many}`;
  const cards = [
    { label: "log entries", value: fmt(s.total), sub: `${plural(s.distinctMessages, "distinct message", "distinct messages")} · ${plural(s.distinctTemplates, "template", "templates")}` },
    { label: "errors", value: fmt(s.errors), sub: `${pct(s.errorRate)} of all entries`, cls: s.errors ? "alarm" : "good" },
    { label: "warnings", value: fmt(s.warnings), sub: s.warnings ? "see timeline" : "none", cls: s.warnings ? "" : "good" },
    { label: "sessions", value: fmt(s.sessions.length), sub: `${span} of activity` },
    { label: "entries per minute", value: rate(s.eventsPerMin), sub: "average over the whole session span" },
    { label: "not yet pushed", value: fmt(s.unpushed), sub: "logs.pushed = 0", cls: s.unpushed ? "" : "good" },
  ];
  el("kpis").innerHTML = cards.map((c) =>
    `<div class="kpi ${c.cls || ""}"><span>${esc(c.label)}</span><b>${esc(c.value)}</b><small title="${esc(c.sub)}">${esc(c.sub)}</small></div>`).join("");

  if (worst) {
    const box = document.createElement("div");
    box.className = "kpi alarm";
    box.innerHTML = `<span>most common error</span><b>${fmt(s.topError.count)}×</b>
      <small title="${esc(worst)}">${esc(worst.length > 46 ? worst.slice(0, 46) + "…" : worst)}</small>`;
    box.style.gridColumn = "span 2";
    box.style.cursor = "pointer";
    box.title = "Filter the table to this message";
    box.onclick = () => filterByTemplate(s.topError);
    el("kpis").append(box);
  }
  el("db-path").textContent = `${s.path} · ${fmtFull(s.fromMs)} → ${fmtFull(s.toMs)}`;
  el("export").href = `api/export?format=csv&${params()}`;
}

function renderChips(s) {
  const box = el("level-chips");
  box.innerHTML = s.levels.map((l) => {
    const on = !state.levels.size || state.levels.has(l.level);
    const color = levelColor(l.name, l.level);
    return `<button class="chip" type="button" data-level="${l.level}" aria-pressed="${on}"
      style="--fg:${color}"><span class="dot"></span>${esc(l.name)} <span class="cnt">${fmt(l.count)}</span></button>`;
  }).join("");
  box.querySelectorAll("button").forEach((b) => b.addEventListener("click", () => {
    const level = Number(b.dataset.level);
    const known = new Set(s.levels.map((l) => l.level));
    // First click isolates that level, clicking the only active one again means
    // "show everything"; further clicks add/remove levels from the selection.
    if (!state.levels.size) state.levels = new Set([level]);
    else if (state.levels.size === 1 && state.levels.has(level)) state.levels.clear();
    else {
      if (state.levels.has(level)) state.levels.delete(level); else state.levels.add(level);
      if (state.levels.size === known.size) state.levels.clear();
    }
    state.offset = 0;
    load({ timeline: true });
  }));
}

function renderTimeline(tl) {
  const c = chart("timeline");
  if (!tl.buckets.length) return showEmpty("timeline");
  const p = palette();
  const levels = state.levelOrder.filter((l) => tl.buckets.some((b) => b.levels[String(l)]));
  const opt = baseOption();
  opt.grid = { left: 8, right: 16, top: 30, bottom: 46, containLabel: true };
  opt.tooltip.trigger = "axis";
  opt.tooltip.axisPointer = { type: "shadow" };
  opt.tooltip.formatter = (items) => {
    if (!items.length) return "";
    const t = new Date(items[0].value[0]);
    const rows = items.filter((i) => i.value[1]).reverse()
      .map((i) => `<div><span style="color:${i.color}">●</span> ${esc(i.seriesName)}: <b>${fmt(i.value[1])}</b></div>`).join("");
    const total = items.reduce((a, i) => a + i.value[1], 0);
    return `<div style="font-size:11px;color:${p.dim}">${esc(fmtFull(t.getTime()))} · bucket ${fmtDuration(tl.bucketMs / 1000)}</div>
      ${rows || '<div>empty</div>'}<div style="margin-top:3px;color:${p.dim}">total ${fmt(total)}</div>`;
  };
  opt.xAxis = {
    type: "time", min: tl.fromMs, max: tl.toMs, ...axisStyle(p), splitLine: { show: false },
    axisLabel: {
      color: p.dim, fontSize: 11, hideOverlap: true,
      // one day or less in view: clock times; longer: date stamps
      formatter: (v) => (tl.toMs - tl.fromMs <= 86400000
        ? timeFmt.format(new Date(v))
        : new Intl.DateTimeFormat(undefined, { month: "short", day: "2-digit" }).format(new Date(v))),
    },
  };
  opt.yAxis = { type: "value", name: "entries", nameTextStyle: { color: p.faint, fontSize: 10, align: "left" }, ...axisStyle(p) };
  opt.legend.data = levels.map(levelName);
  opt.series = levels.map((l) => ({
    name: levelName(l),
    type: "bar",
    stack: "entries",
    barMaxWidth: 26,
    barMinHeight: 0,
    itemStyle: { color: levelColor(levelName(l), l) },
    data: tl.buckets.map((b) => [b.t, b.levels[String(l)] || 0]),
  }));
  opt.dataZoom = [
    { type: "inside", filterMode: "none" },
    { type: "slider", height: 18, bottom: 12, filterMode: "none", borderColor: p.border, fillerColor: "rgba(120,140,170,.18)", handleStyle: { color: p.dim }, dataBackground: { lineStyle: { color: p.faint }, areaStyle: { color: p.sunken } }, textStyle: { color: p.faint, fontSize: 10 } },
  ];
  c.setOption(opt, true);
  el("timeline-hint").textContent =
    `${levels.length} level series · ${tl.buckets.length} buckets of ${fmtDuration(tl.bucketMs / 1000)} · drag to zoom — the window becomes the time filter, double click to clear`;
}

// Turning the visible timeline window into the shared time filter is what makes
// the other panels answer questions about one run of the dog.
function wireTimelineZoom() {
  const c = chart("timeline");
  let timer, lastEvent = null, lastRange = null;

  c.on("datazoom", (e) => {
    // The event carries the new window; getOption() is only a fallback because
    // it lags behind inside-zoom gestures.
    lastEvent = (e && e.batch && e.batch[0]) || e || null;
    clearTimeout(timer);
    timer = setTimeout(() => {
      const tl = state.timeline;
      if (!tl) return;
      const span = tl.toMs - tl.fromMs || 1;
      const opt = c.getOption();
      const dz = (Array.isArray(opt.dataZoom) ? opt.dataZoom : [opt.dataZoom])[0] || {};
      const src = { ...dz, ...Object.fromEntries(Object.entries(lastEvent || {}).filter(([, v]) => v != null)) };

      let from = src.startValue != null ? +src.startValue : tl.fromMs + ((src.start ?? 0) / 100) * span;
      let to = src.endValue != null ? +src.endValue : tl.toMs - ((100 - (src.end ?? 100)) / 100) * span;
      if (to - from >= span - 1) { from = to = null; } // zoomed back out: clear

      const key = `${from}|${to}`;
      if (key === lastRange) return;
      lastRange = key;
      state.from = from == null ? null : Math.round(from);
      state.to = to == null ? null : Math.round(to);
      state.offset = 0;
      el("timeline-hint").textContent = from == null
        ? `full range · ${tl.buckets.length} buckets of ${fmtDuration(tl.bucketMs / 1000)}`
        : `filtered to ${fmtFull(from)} → ${fmtFull(to)} · double click the chart to clear`;
      load({ timeline: false });
    }, 450);
  });
  el("timeline").addEventListener("dblclick", () => {
    c.dispatchAction({ type: "dataZoom", start: 0, end: 100 });
  });
}

function renderLevels(s) {
  const c = chart("levels");
  if (!(s.levels || []).length) return showEmpty("levels");
  const p = palette();
  const single = s.levels.length === 1;
  const opt = baseOption();
  opt.series = [{
    type: "pie",
    radius: single ? ["62%", "82%"] : ["52%", "78%"],
    center: ["50%", single ? "52%" : "56%"],
    avoidLabelOverlap: true,
    itemStyle: { borderColor: p.panel, borderWidth: 2 },
    // A single slice would otherwise have its outside label clipped by the
    // panel edge, so put the text in the middle of the ring.
    label: single
      ? { position: "center", formatter: "{b|{b}}\n{v|{d} %}", color: p.text, fontSize: 12, rich: { b: { color: p.dim, fontSize: 11 }, v: { color: p.text, fontSize: 16, fontWeight: 600, padding: [4, 0, 0, 0] } } }
      : { formatter: "{b}\n{d} %", color: p.dim, fontSize: 11 },
    labelLine: single ? { show: false } : { length: 8, length2: 8 },
    emphasis: single ? { scale: false } : {},
    data: s.levels.map((l) => ({ name: l.name, value: l.count, level: l.level, itemStyle: { color: levelColor(l.name, l.level) } })),
  }];
  opt.tooltip.formatter = (i) => `<b>${esc(i.name)}</b> (raw level ${(i.data.level ?? 0)})<br>${fmt(i.value)} entries · ${i.percent.toFixed(1)} %`;
  c.setOption(opt, true);
  c.off("click");
  c.on("click", (i) => {
    const raw = s.levels[i.dataIndex].level;
    state.levels = raw == null ? new Set() : new Set([raw]);
    state.offset = 0;
    load({ timeline: true });
  });
}

function renderComponents(s) {
  const c = chart("components");
  if (!(s.components || []).length) return showEmpty("components");
  const p = palette();
  const rows = [...s.components].reverse();
  const levels = state.levelOrder;
  const opt = baseOption();
  opt.grid = { left: 8, right: 40, top: 26, bottom: 4, containLabel: true };
  opt.tooltip.formatter = (i) => {
    const comp = rows[i.dataIndex];
    const parts = levels.map((l) => {
      const raw = comp.extra ? JSON.parse(comp.extra)[String(l)] : 0;
      return raw ? `<div><span style="color:${levelColor(levelName(l), l)}">●</span> ${esc(levelName(l))}: ${fmt(raw)}</div>` : "";
    }).join("");
    return `<b>${esc(comp.key)}</b><br>${fmt(comp.count)} entries · ${pct(comp.share)} of all<br>${parts}`;
  };
  opt.xAxis = { type: "value", ...axisStyle(p) };
  opt.yAxis = { type: "category", data: rows.map((r) => r.key), ...axisStyle(p), splitLine: { show: false }, axisLabel: { color: p.text, fontSize: 11.5 } };
  opt.series = levels.map((l) => ({
    name: levelName(l),
    type: "bar",
    stack: "c",
    barMaxWidth: 18,
    itemStyle: { color: levelColor(levelName(l), l) },
    data: rows.map((r) => (r.extra ? (JSON.parse(r.extra)[String(l)] || 0) : 0)),
  }));
  opt.legend.data = levels.map(levelName);
  c.setOption(opt, true);
  c.off("click");
  c.on("click", (i) => {
    const name = rows[i.dataIndex]?.key;
    if (!name) return;
    state.components = state.components.has(name) ? new Set() : new Set([name]);
    state.offset = 0;
    load({ timeline: true });
  });
}

function renderHeatmap(s) {
  const c = chart("heatmap");
  const levels = state.levelOrder;
  const comps = [...s.components].map((x) => x.key).reverse();
  if (!comps.length || !levels.length) return showEmpty("heatmap");
  const p = palette();
  const lookup = new Map(s.componentLevel.map((m) => [`${m.key}|${m.level}`, m.count]));
  const data = [];
  let max = 1;
  comps.forEach((comp, y) => levels.forEach((l, x) => {
    const v = lookup.get(`${comp}|${l}`) || 0;
    max = Math.max(max, v);
    data.push([x, y, v]);
  }));
  const opt = baseOption();
  opt.grid = { left: 8, right: 12, top: 14, bottom: 44, containLabel: true };
  opt.tooltip.formatter = (i) => `<b>${esc(comps[i.value[1]])}</b> · ${esc(levelName(levels[i.value[0]]))}<br>${fmt(i.value[2])} entries`;
  opt.xAxis = { type: "category", data: levels.map(levelName), ...axisStyle(p), splitLine: { show: false }, axisLabel: { color: p.dim, fontSize: 11 } };
  opt.yAxis = { type: "category", data: comps, ...axisStyle(p), splitLine: { show: false }, axisLabel: { color: p.text, fontSize: 11 } };
  opt.visualMap = {
    min: 0, max, calculable: false, orient: "horizontal", left: "center", bottom: 0,
    itemHeight: 80, itemWidth: 10, textStyle: { color: p.faint, fontSize: 10 },
    inRange: { color: [p.sunken, cssVar("--series-3"), cssVar("--series-5")] },
  };
  opt.series = [{
    type: "heatmap", data,
    label: { show: true, fontSize: 10, color: p.text, formatter: ({ value }) => (value[2] ? fmt(value[2]) : "") },
    itemStyle: { borderColor: p.panel, borderWidth: 1 },
    emphasis: { itemStyle: { shadowBlur: 4, shadowColor: "rgba(0,0,0,.3)" } },
  }];
  c.setOption(opt, true);
}

function renderTemplates(list) {
  const c = chart("templates");
  const items = list.templates;
  if (!items.length) return showEmpty("templates");
  const p = palette();
  const rows = [...items].reverse();
  const short = (t) => (t.length > 58 ? t.slice(0, 55) + "…" : t);
  const opt = baseOption();
  opt.grid = { left: 8, right: 56, top: 10, bottom: 4, containLabel: true };
  opt.tooltip.trigger = "item";
  opt.tooltip.formatter = (i) => {
    const t = rows[i.dataIndex];
    return `<div style="max-width:380px"><b>${esc(t.template)}</b>
      <div style="margin-top:4px"><span style="color:${levelColor(t.levelName, t.level)}">●</span> ${esc(t.levelName)} · <code>${esc(t.component)}</code></div>
      <div>${fmt(t.count)} entries · ${pct(t.share)} of the selection</div>
      <div style="color:${p.faint}">${t.variants} raw variants merged · ${t.sessions} session(s)</div>
      <div style="color:${p.faint}">${esc(fmtDateTime(t.firstMs))} → ${esc(fmtDateTime(t.lastMs))}</div>
      <div style="margin-top:4px;color:${p.dim}">${esc(t.example)}</div></div>`;
  };
  opt.xAxis = { type: "value", ...axisStyle(p) };
  opt.yAxis = {
    type: "category", data: rows.map((r) => short(r.template)),
    ...axisStyle(p), splitLine: { show: false },
    axisLabel: { color: p.text, fontSize: 11, width: 340, overflow: "truncate" },
  };
  opt.series = [{
    type: "bar",
    barMaxWidth: 16,
    data: rows.map((r) => ({ value: r.count, itemStyle: { color: levelColor(r.levelName, r.level), borderRadius: [0, 3, 3, 0] } })),
    label: { show: true, position: "right", color: p.dim, fontSize: 11, formatter: ({ value }) => fmt(value) },
  }];
  c.setOption(opt, true);
  c.resizeToContent?.();
  c.off("click");
  c.on("click", (i) => { const t = rows[i.dataIndex]; if (t) filterByTemplate(t); });
}

// The API filters on message text, so a template click becomes a LIKE search
// for the literal text before the first placeholder.
function filterByTemplate(t) {
  const idx = t.template.indexOf("{");
  const prefix = (idx > 4 ? t.template.slice(0, idx) : t.template).trim();
  state.q = prefix.length > 60 ? prefix.slice(0, 60) : prefix;
  state.levels = new Set([t.level]);
  state.components = new Set([t.component]);
  state.offset = 0;
  el("search").value = state.q;
  load({ timeline: true });
  document.querySelector("#logs").scrollIntoView({ behavior: "smooth", block: "center" });
}

function renderSessions(list) {
  const body = document.querySelector("#sessions tbody");
  if (!list.length) { body.innerHTML = `<tr><td colspan="5" class="muted">no sessions</td></tr>`; return; }
  body.innerHTML = list.map((s) => {
    const active = state.sessions.has(s.sessionId) ? " class=\"active\"" : "";
    const detail = s.topError || s.firstMessage || "";
    return `<tr${active} data-session="${esc(s.sessionId)}" title="${esc(detail)}">
      <td class="mono">${esc(fmtDateTime(s.fromMs))}</td>
      <td class="num">${fmt(s.total)}</td>
      <td class="num" style="color:${s.errors ? cssVar("--error") : cssVar("--text-faint")}">${fmt(s.errors)}</td>
      <td class="num">${fmtDuration(s.durationS)}</td>
      <td class="msg">${esc(detail)}</td></tr>`;
  }).join("");
  body.querySelectorAll("tr").forEach((tr) => tr.addEventListener("click", () => {
    const id = tr.dataset.session;
    state.sessions = state.sessions.has(id) && state.sessions.size === 1 ? new Set() : new Set([id]);
    state.offset = 0;
    load({ timeline: true });
  }));
}

/* ------------------------------------------------------------------ metrics */

async function renderMetrics() {
  const m = await api("metrics");
  const box = el("metrics");
  const groups = [
    ...Object.entries(m.numeric || {}).map(([k, v]) => ["series", k, v]),
    ...Object.entries(m.distribution || {}).map(([k, v]) => ["hist", k, v]),
    ...Object.entries(m.categorical || {}).map(([k, v]) => ["cat", k, v]),
  ];
  if (m.position?.length) groups.push(["pos", "position", m.position]);

  // Drop charts that no longer have a matching field.
  for (const [id, c] of charts) {
    if (id.startsWith("m_")) { c.dispose(); charts.delete(id); }
  }
  if (!groups.length) {
    box.innerHTML = `<div class="empty">the <code>fields</code> payload of the current selection holds no numbers</div>`;
    return;
  }
  box.innerHTML = groups.map(([kind, key]) =>
    `<div class="metric"><h3 class="metric-title">${esc(key)} <span class="muted">${kind === "series" ? "over time" : kind === "hist" ? "value distribution" : kind === "pos" ? "x/y trace" : "distinct values"}</span></h3>
       <div class="chart" id="m_${kind}_${esc(key)}"></div></div>`).join("");

  for (const [kind, key, data] of groups) {
    const c = chart(`m_${kind}_${key}`);
    if (!c) continue;
    const p = palette();
    const opt = baseOption();
    opt.grid = { left: 8, right: 14, top: 14, bottom: 6, containLabel: true };

    if (kind === "series") {
      opt.xAxis = { type: "time", ...axisStyle(p), axisLabel: { color: p.dim, fontSize: 10, hideOverlap: true } };
      opt.yAxis = { type: "value", scale: true, ...axisStyle(p) };
      opt.series = [{
        type: "line", symbolSize: 6, showSymbol: data.length <= 200,
        lineStyle: { width: 1.5, color: p.series[1] }, itemStyle: { color: p.series[1] },
        areaStyle: { opacity: .08, color: p.series[1] },
        data: data.map((d) => [d.t, d.v]),
      }];
      opt.tooltip.formatter = (i) => `${esc(fmtFull(+i.value[0]))}<br><b>${esc(key)}</b> = ${fmt(i.value[1])}`;
    } else if (kind === "hist" || kind === "cat") {
      const rows = data.slice(0, 12).reverse();
      // A category axis silently turns numeric-looking labels into a value
      // scale, so code-like values ("100", "2004") get a marker prefix.
      const label = (v) => (/^-?\d+(?:\.\d+)?$/.test(String(v)) ? `#${v}` : String(v));
      opt.grid = { left: 8, right: 44, top: 10, bottom: 4, containLabel: true };
      opt.xAxis = { type: "value", ...axisStyle(p) };
      opt.yAxis = { type: "category", data: rows.map((r) => label(r.key)), ...axisStyle(p), splitLine: { show: false }, axisLabel: { color: p.text, fontSize: 11 } };
      opt.series = [{ type: "bar", barMaxWidth: 16, itemStyle: { color: p.series[0], borderRadius: [0, 3, 3, 0] }, data: rows.map((r) => r.count), label: { show: true, position: "right", color: p.dim, fontSize: 10 } }];
      opt.tooltip.formatter = (i) => `<b>${esc(key)}</b> = ${esc(rows[i.dataIndex].key)}<br>${fmt(i.value)} samples · ${pct(rows[i.dataIndex].share)}`;
    } else if (kind === "pos") {
      opt.grid = { left: 8, right: 60, top: 14, bottom: 6, containLabel: true };
      opt.xAxis = { type: "value", name: "x", nameTextStyle: { color: p.faint }, scale: true, ...axisStyle(p) };
      opt.yAxis = { type: "value", name: "y", nameTextStyle: { color: p.faint }, scale: true, ...axisStyle(p) };
      opt.visualMap = { min: data[0].t, max: data[data.length - 1].t, right: 0, itemHeight: 70, textStyle: { color: p.faint, fontSize: 9 }, calculable: false, formatter: (v) => fmtTime(v), inRange: { color: [p.series[0], p.series[4]] } };
      opt.series = [{ type: "scatter", symbolSize: 9, data: data.map((d) => [d.x, d.y, d.t, d.z]), }];
      opt.tooltip.formatter = (i) => `${esc(fmtFull(+i.value[2]))}<br>x ${i.value[0].toFixed(3)} · y ${i.value[1].toFixed(3)} · z ${(+i.value[3]).toFixed(3)}`;
    }
    c.setOption(opt, true);
  }
}

/* --------------------------------------------------------------- log table */

function renderLogs(page) {
  page.rows = page.rows || [];
  const body = document.querySelector("#logs tbody");
  el("table-count").textContent = `${fmt(page.total)} entries`;
  const from = page.total ? page.offset + 1 : 0;
  const to = Math.min(page.offset + page.limit, page.total);
  el("page-info").textContent = page.total ? `${fmt(from)}–${fmt(to)} of ${fmt(page.total)}` : "empty";
  el("page-prev").disabled = page.offset <= 0;
  el("page-next").disabled = to >= page.total;

  if (!page.rows.length) {
    body.innerHTML = `<tr><td colspan="5" class="muted">no log lines match — widen the filters</td></tr>`;
    return;
  }
  body.innerHTML = page.rows.map((r) => `
    <tr data-id="${r.id}" title="${esc(r.message)}">
      <td class="mono">${esc(fmtTime(r.wallMs))}</td>
      <td><span class="badge" style="--bg-level:${levelColor(r.levelName, r.level)}">${esc(r.levelName)}</span> <span class="muted mono">#${r.level}</span></td>
      <td class="mono">${esc(r.component)}</td>
      <td class="msg">${esc(r.message)}</td>
      <td class="mono muted">${esc(r.sessionId.slice(0, 8))}</td>
    </tr>`).join("");

  body.querySelectorAll("tr").forEach((tr) => tr.addEventListener("click", () => {
    const row = page.rows.find((r) => String(r.id) === tr.dataset.id);
    if (row) openDetail(row);
  }));
}

function openDetail(r) {
  const drawer = el("detail");
  const tpl = el("tpl-detail");
  drawer.innerHTML = "";
  drawer.append(tpl.content.cloneNode(true));
  drawer.hidden = false;

  const q = (s) => drawer.querySelector(s);
  const badge = q(".badge");
  badge.textContent = r.levelName;
  badge.style.setProperty("--bg-level", levelColor(r.levelName, r.level));
  q(".row-label .mono").textContent = `#${r.id} · raw level ${r.level}`;
  q("h3").textContent = r.component;

  const fields = kvPairs("fields", r.fields);
  const rows = [
    ["time (local)", fmtFull(r.wallMs)],
    ["time (UTC)", new Date(r.wallMs).toISOString()],
    ["monotonic ns", `${r.monoNs} (${(r.monoNs / 1e9).toFixed(3)} s since boot)`],
    ["session", r.sessionId],
    ["device", r.deviceId],
    ["component", r.component],
    ["level", `${r.levelName} (logs.level = ${r.level})`],
    ["pushed", r.pushed ? "yes" : "no"],
    ["message template", r.template || "–"],
    ...fields,
  ];
  q(".kv").innerHTML = rows.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join("");
  q(".raw").textContent = r.message;
  drawer.querySelector("[data-close]").addEventListener("click", closeDetail);
  drawer.querySelectorAll("dd").forEach((dd) => dd.title = "click to copy");
  drawer.querySelector(".kv").addEventListener("click", (e) => {
    if (e.target.tagName === "DD") navigator.clipboard?.writeText(e.target.textContent);
  });
}

function kvPairs(_, raw) {
  try {
    const obj = JSON.parse(raw || "{}");
    return Object.entries(obj).map(([k, v]) => [`field · ${k}`, String(v)]);
  } catch { return [["fields (raw)", raw]]; }
}

function closeDetail() { el("detail").hidden = true; }

/* ------------------------------------------------------------------- load */

let inflight = [];

function cancelInflight() {
  inflight.forEach((c) => c.abort());
  inflight = [];
}

async function load({ timeline = true } = {}) {
  cancelInflight();
  const ctrl = new AbortController();
  inflight.push(ctrl);
  const opts = { signal: ctrl.signal };
  const get = async (path, extra) => {
    const res = await fetch(`api/${path}?${params(extra)}`, { headers: { accept: "application/json" }, signal: ctrl.signal });
    if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
    return res.json();
  };

  try {
    const tasks = [
      get("summary"), get("templates", { limit: 18 }),
      get("logs", { limit: state.limit, offset: state.offset, order: state.order }),
    ];
    if (timeline) tasks.push(get("timeline", state.bucket ? { bucket: state.bucket } : {}));
    const [summary, templates, page, timelineData] = await Promise.all(tasks);

    state.summary = summary;
    state.levelOrder = summary.levelOrder || [];
    state.levelNames = Object.fromEntries((summary.levels || []).map((l) => [String(l.level), l.name]));
    for (const l of summary.levelOrder || []) if (!(String(l) in state.levelNames)) state.levelNames[String(l)] = `level-${l}`;

    if (timelineData) {
      state.timeline = timelineData;
      renderTimeline(timelineData);
    }
    renderKPIs(summary);
    renderChips(summary);
    renderLevels(summary);
    renderComponents(summary);
    renderHeatmap(summary);
    renderTemplates(templates);
    renderSessions(summary.sessions || []);
    renderLogs(page);
    syncLocation();
    renderMetrics().catch(() => { });
  } catch (err) {
    if (err.name === "AbortError") return;
    el("db-path").textContent = String(err.message || err);
    console.error(err);
  }
}

function redraw() {
  // Every render* function reads the CSS custom properties when it draws, so a
  // theme change only needs a fresh fetch + re-render. Disposing the charts
  // here would leave panels that are not re-fetched (the timeline during
  // pagination) permanently blank.
  load({ timeline: true });
}

/* ------------------------------------------------------------------- wire */

function wireControls() {
  let timer;
  el("search").addEventListener("input", (e) => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      state.q = e.target.value.trim();
      state.offset = 0;
      load({ timeline: true });
    }, 300);
  });

  el("reset").addEventListener("click", () => {
    Object.assign(state, { levels: new Set(), components: new Set(), sessions: new Set(), q: "", from: null, to: null, offset: 0 });
    el("search").value = "";
    redraw();
  });

  el("page-prev").addEventListener("click", () => { state.offset = Math.max(0, state.offset - state.limit); load({ timeline: false }); });
  el("page-next").addEventListener("click", () => { state.offset += state.limit; load({ timeline: false }); });

  document.querySelector("#logs thead th[data-sort]").addEventListener("click", () => {
    state.order = state.order === "desc" ? "asc" : "desc";
    state.offset = 0;
    load({ timeline: false });
  });

  addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeDetail();
    if (e.key === "/" && document.activeElement !== el("search")) { e.preventDefault(); el("search").focus(); }
  });

  addEventListener("resize", () => { for (const [, c] of charts) c.resize(); });
}

// Console + smoke-test handle (`dash.state`, `dash.charts`).
window.dash = { state, charts, load, params, levelName };

initTheme();
wireControls();
wireTimelineZoom();
readLocationState();
load({ timeline: true });
