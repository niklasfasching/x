const light = ["#2a78d6", "#eb6834", "#1baf7a", "#eda100", "#e87ba4", "#008300", "#6250d6", "#e34948"]
const dark = ["#3987e5", "#d95926", "#199e70", "#c98500", "#d55181", "#0ca30c", "#9085e9", "#e66767"]
const vars = cs => cs.map((c, i) => `--c${i}: ${c};`).join("\n")
document.head.append(Object.assign(document.createElement("style"), {textContent: `
:root {
  color-scheme: light dark;
  --surface: #fcfcfb;
  --ink: #0b0b0b;
  --ink-2: #52514e;
  --muted: #898781;
  --grid: #e1e0d9;
  --border: rgba(11, 11, 11, 0.10);
  --good: #0ca30c;
  --critical: #d03b3b;
  ${vars(light)}
}
@media (prefers-color-scheme: dark) {
  :root {
    --surface: #1a1a19;
    --ink: #f0efec;
    --ink-2: #c3c2b7;
    --grid: #2c2c2a;
    --border: rgba(255, 255, 255, 0.10);
    ${vars(dark)}
  }
}
body {
  margin: 0;
  padding: 0 16px 32px;
  background: var(--surface);
  color: var(--ink);
  font: 12px/1.45 ui-monospace, "SF Mono", "Cascadia Mono", Menlo, Consolas, monospace;
}
main {
  max-width: 1500px;
  margin: 0 auto;
}
header {
  position: sticky;
  top: 0;
  z-index: 1;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0 16px;
  padding: 8px 0 4px;
  border-bottom: 1px solid var(--grid);
  background: var(--surface);
  h1 {
    margin: 0;
    font-size: 14px;
  }
  a {
    color: inherit;
  }
  nav {
    display: flex;
    margin-left: auto;
  }
  button {
    padding: 1px 8px;
    border: 0;
    border-radius: 3px;
    background: none;
    color: var(--muted);
    font: inherit;
    cursor: pointer;
    &[aria-pressed="true"] {
      background: var(--ink);
      color: var(--surface);
    }
  }
  output {
    flex-basis: 100%;
    min-height: 1.45em;
    overflow: hidden;
    color: var(--ink-2);
    white-space: nowrap;
    text-overflow: ellipsis;
  }
}
h2 {
  margin: 0;
  color: var(--muted);
  font-size: 11px;
  font-weight: 400;
  letter-spacing: 0.06em;
  text-transform: uppercase;
}
.charts {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: 6px 20px;
  padding: 8px 0 4px;
  .wide {
    grid-column: span 2;
  }
}
.chart {
  margin: 0;
  min-width: 0;
  figcaption, .keys {
    display: flex;
    flex-wrap: wrap;
    gap: 0 12px;
    align-items: baseline;
    min-height: 18px;
  }
  b {
    font-weight: 600;
    margin-right: auto;
  }
  output {
    display: inline-block;
    font-variant-numeric: tabular-nums;
    text-align: right;
  }
  .key {
    padding: 0 0 0 4px;
    border: 0;
    border-left: 8px solid var(--c);
    background: none;
    color: inherit;
    font: inherit;
    white-space: nowrap;
    user-select: none;
    -webkit-touch-callout: none;
    &[aria-pressed="false"] {
      opacity: 0.4;
    }
  }
}
.plot {
  position: relative;
  height: 56px;
  margin-bottom: 14px;
  border-bottom: 1px solid var(--grid);
  touch-action: pan-y;
  user-select: none;
  svg {
    position: absolute;
    inset: 6px 0 0;
    width: 100%;
    height: calc(100% - 6px);
    overflow: visible;
  }
  path {
    vector-effect: non-scaling-stroke;
  }
  .grid {
    stroke: var(--grid);
  }
  .line {
    fill: none;
    stroke: var(--c);
    stroke-width: 1.5;
    stroke-linejoin: round;
  }
  .area {
    fill: var(--c);
    opacity: 0.15;
  }
  .y, .x {
    position: absolute;
    color: var(--muted);
    font-size: 10px;
    line-height: 1;
    pointer-events: none;
  }
  .y {
    left: 0;
    padding-right: 3px;
    transform: translateY(-50%);
    background: var(--surface);
  }
  .x {
    top: calc(100% + 3px);
    transform: translateX(-50%);
    white-space: nowrap;
  }
  .cross {
    position: absolute;
    top: 0;
    bottom: 0;
    border-left: 1px dashed var(--ink);
    pointer-events: none;
  }
}
`}))

export const h = (tag, props = {}, ...kids) => {
  const e = Object.assign(document.createElement(tag), props)
  e.append(...kids)
  return e
}
const s = (tag, attrs) => {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag)
  for (const k in attrs) e.setAttribute(k, attrs[k])
  return e
}
const pad = n => String(n).padStart(2, "0")
export const clock = t => {
  const d = new Date(t)
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}
export const dur = ms => {
  const s = Math.round(ms / 1000), units = [[86400, "d"], [3600, "h"], [60, "m"], [1, "s"]]
  const i = Math.min(units.findIndex(u => s >= u[0]) >>> 0, 3), [a, b] = [units[i], units[i + 1]]
  return `${Math.floor(s / a[0])}${a[1]}` + (b ? ` ${Math.floor(s % a[0] / b[0])}${b[1]}` : "")
}
export const size = n => n >= 2 ** 30 ? (n / 2 ** 30).toFixed(1) + " GB" : n >= 2 ** 20 ? (n / 2 ** 20).toFixed(1) + " MB" : (n / 1024).toFixed(1) + " KB"
export const fmt = v => Math.abs(v) >= 100 ? v.toFixed(0) : Math.abs(v) >= 10 ? v.toFixed(1) : String(+v.toFixed(2))
let hidden = {}, cursor = null
try {
  hidden = JSON.parse(localStorage.chartHidden ?? "{}")
} catch {}

const point = t => {
  cursor = t
  for (const e of document.querySelectorAll(".cursor")) e.oncursor(t)
}
document.addEventListener("pointerdown", e => e.target.closest(".plot") || point(null))

export function plot(t0, t1) {
  const el = h("div", {className: "plot cursor"}), cross = h("div", {className: "cross"}), pct = t => (t - t0) / (t1 - t0) * 100 + "%"
  el.onpointerdown = el.onpointermove = e => point(t0 + Math.min(Math.max((e.clientX - el.getBoundingClientRect().left) / el.clientWidth, 0), 1) * (t1 - t0))
  el.onpointerleave = e => e.pointerType == "mouse" && point(null)
  el.oncursor = t => {
    cross.hidden = t == null
    cross.style.left = pct(t)
  }
  el.append(cross)
  el.oncursor(cursor)
  let labels = []
  new ResizeObserver(() => {
    const step = [1, 5, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 10080, 20160].map(m => m * 60e3).find(s => (t1 - t0) / s <= Math.max(2, el.clientWidth / 64))
    const o = new Date(t0).getTimezoneOffset() * 60e3
    labels.forEach(l => l.remove())
    labels = []
    for (let t = Math.ceil((t0 - o) / step) * step + o; t < t1; t += step) {
      const d = new Date(t), hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
      labels.push(h("span", {className: "x", style: `left: ${pct(t)}`,
        textContent: step >= 86400e3 ? `${pad(d.getMonth() + 1)}-${pad(d.getDate())}` : t1 - t0 > 86400e3 ? `${d.getDate()}. ${hm}` : hm}))
    }
    el.append(...labels)
  }).observe(el)
  return el
}
export function chart(o) {
  const key = x => `${o.title}\t${x.name}`, on = x => !(hidden[key(x)] ?? x.off), format = o.fmt ?? fmt
  const series = o.series.map((x, i) => ({...x, c: typeof x.color == "string" ? x.color : `var(--c${x.color ?? i})`, points: x.points.filter(p => p[0] >= o.t0 && p[0] <= o.t1)}))
  const values = series.filter(on).flatMap(x => x.points.map(p => p[1])).filter(v => v != null)
  let [lo, hi] = values.length ? [Math.min(...values), Math.max(...values)] : [0, 1]
  if (o.zero ?? true) [lo, hi] = [Math.min(lo, 0), Math.max(hi, 0)]
  const raw = (hi - lo) / 3 || Math.abs(hi) || 1, mag = 10 ** Math.floor(Math.log10(raw)), step = [1, 2, 2.5, 5, 10].map(m => m * mag).find(s => s >= raw)
  lo = Math.floor(lo / step) * step
  hi = Math.max(Math.ceil(hi / step) * step, lo + step)
  const X = t => ((t - o.t0) / (o.t1 - o.t0) * 1000).toFixed(1), Y = v => (100 - (v - lo) / (hi - lo) * 100).toFixed(2)
  const line = seg => seg.map(([t, v]) => `${X(t)} ${Y(v)}`).join("L")
  const fig = h("figure", {className: o.wide ? "chart wide" : "chart"}), el = plot(o.t0, o.t1), svg = s("svg", {viewBox: "0 0 1000 100", preserveAspectRatio: "none"})
  for (let v = lo; v <= hi + step / 2; v += step) {
    svg.append(s("path", {class: "grid", d: `M0 ${Y(v)}H1000`}))
    el.append(h("span", {className: "y", textContent: format(v), style: `top: calc(6px + (100% - 6px) * ${(hi - v) / (hi - lo)})`}))
  }
  for (const x of series.filter(on)) {
    const segs = x.points.reduce((a, p) => (p[1] == null ? a.at(-1).length && a.push([]) : a.at(-1).push(p), a), [[]]).filter(g => g.length)
    if (x.fill) svg.append(s("path", {class: "area", style: `--c: ${x.c}`, d: segs.map(g => `M${X(g[0][0])} ${Y(Math.max(lo, 0))}L${line(g)}L${X(g.at(-1)[0])} ${Y(Math.max(lo, 0))}Z`).join("")}))
    svg.append(s("path", {class: "line", style: `--c: ${x.c}`, d: segs.map(g => "M" + line(g)).join("")}))
  }
  el.prepend(svg)
  const outputs = series.map(x => h("output", {style: `min-width: ${Math.max(1, ...x.points.filter(p => p[1] != null).map(p => format(p[1]).length))}ch`}))
  const pick = (x, toggle) => {
    const solo = series.every(y => on(y) == (y == x))
    for (const y of series) hidden[key(y)] = toggle ? (y == x ? on(y) : !on(y)) : !solo && y != x
    try {
      localStorage.chartHidden = JSON.stringify(hidden)
    } catch {}
    fig.replaceWith(chart(o))
  }
  fig.append(h("figcaption", {}, h("b", {textContent: o.title}), ...series.length == 1 ? outputs : []), el)
  if (series.length > 1) fig.append(h("div", {className: "keys"}, ...series.map((x, i) => {
    let timer = null, long = false
    return h("button", {
      className: "key", style: `--c: ${x.c}`, ariaPressed: String(on(x)),
      onpointerdown: () => {
        long = false
        timer = setTimeout(() => (long = true, pick(x, true)), 500)
      },
      onpointerup: () => clearTimeout(timer),
      onpointerleave: () => clearTimeout(timer),
      oncontextmenu: e => e.preventDefault(),
      onclick: e => long || pick(x, e.ctrlKey || e.metaKey || e.shiftKey),
    }, x.name + " ", outputs[i])
  })))
  const tolerance = Math.max(90e3, (o.t1 - o.t0) / 300), move = el.oncursor
  el.oncursor = t => {
    move(t)
    series.forEach((x, i) => {
      const p = t == null ? x.points.findLast(p => p[1] != null) : x.points.reduce((a, p) => p[1] != null && Math.abs(p[0] - t) < Math.abs((a?.[0] ?? Infinity) - t) ? p : a, null)
      outputs[i].textContent = p && (t == null || Math.abs(p[0] - t) <= tolerance) ? format(p[1]) : "–"
    })
  }
  el.oncursor(cursor)
  return fig
}
