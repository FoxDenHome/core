// The scope page's script (scope.html). nix builds it into scope.js (homeassistant.nix),
// which __init__.py inlines into the page it puts into the firmware.

// /scope/metrics and the stream's LSM1 messages (metrics_json_ in linescope.cpp)
interface LegStats {
  rms: number | null;
  pk_pos: number | null;
  pk_neg: number | null;
  vpp: number | null;
  crest: number | null;
  cyc_min: number | null;
  cyc_max: number | null;
  fund: number | null;
  thd: number | null;
  h: (number | null)[];
}
type LegKey = Exclude<keyof LegStats, "h">;
interface Metrics {
  name: string;
  seq: number;
  uptime_ms: number;
  fs: number | null;
  locked: boolean;
  sync: "L1" | "L2";
  cycles: number;
  freq: number | null;
  freq_min: number | null;
  freq_max: number | null;
  phase: number | null;
  gain_a: number | null;
  gain_b: number | null;
  ppm: number | null;
  invert_b: boolean;
  overruns: number;
  read_errors: number;
  a: LegStats;
  b: LegStats;
  ab: LegStats;
}

// One trace: from /scope/wave (parseWave) or cut out of the stream's ring (cutFrame)
interface Frame {
  n: number;
  dt: number;
  t0: number;
  span?: number;
  triggered: boolean;
  sync_b: boolean;
  roll?: boolean;
  a: Float32Array;
  b: Float32Array;
}

type Channel = "a" | "b" | "ab";
const isChannel = (v: string | undefined): v is Channel => v === "a" || v === "b" || v === "ab";

function $(id: string): HTMLElement {
  const el = document.getElementById(id);
  if (!el) throw new Error(`#${id} missing`);
  return el;
}
function $t<T extends HTMLElement>(id: string, type: new () => T): T {
  const el = $(id);
  if (!(el instanceof type)) throw new Error(`#${id} is not a ${type.name}`);
  return el;
}
const sel = (id: string): HTMLSelectElement => $t(id, HTMLSelectElement);
const canvas = (id: string): HTMLCanvasElement => $t(id, HTMLCanvasElement);
function ctx2d(cv: HTMLCanvasElement): CanvasRenderingContext2D {
  const g = cv.getContext("2d");
  if (!g) throw new Error("no 2d canvas context");
  return g;
}
const fin = (v: number | null | undefined): v is number => v !== null && v !== undefined && isFinite(v);

const css = (n: string): string => getComputedStyle(document.documentElement).getPropertyValue(n).trim();
const C = {
  l1: css("--l1"),
  l2: css("--l2"),
  ab: css("--ab"),
  grid: css("--grid"),
  grid2: css("--grid2"),
  dim: css("--dim"),
  faint: css("--faint"),
  ok: css("--ok"),
};
const show: Record<Channel, boolean> = { a: true, b: true, ab: false };
let running = true,
  single = false,
  frame: Frame | null = null,
  metrics: Metrics | null = null,
  lastOk = 0;
const HDIV = 10,
  VDIV = 8;

function fit(cv: HTMLCanvasElement): boolean {
  const r = cv.getBoundingClientRect(),
    d = window.devicePixelRatio || 1;
  const w = Math.max(1, Math.round(r.width * d)),
    h = Math.max(1, Math.round(r.height * d));
  if (cv.width !== w || cv.height !== h) {
    cv.width = w;
    cv.height = h;
    return true;
  }
  return false;
}
const fmt = (v: number | null | undefined, d = 2): string => (fin(v) ? v.toFixed(d) : "—");

// ---------- scope ----------
const gridCv = canvas("grid"),
  traceCv = canvas("trace");
function drawGrid(): void {
  fit(gridCv);
  const g = ctx2d(gridCv),
    w = gridCv.width,
    h = gridCv.height,
    d = devicePixelRatio || 1;
  g.clearRect(0, 0, w, h);
  g.lineWidth = 1;
  for (let i = 0; i <= HDIV; i++) {
    const x = Math.round((i * (w - 1)) / HDIV) + 0.5;
    g.strokeStyle = i === 0 || i === HDIV ? C.grid2 : C.grid;
    g.beginPath();
    g.moveTo(x, 0);
    g.lineTo(x, h);
    g.stroke();
  }
  for (let i = 0; i <= VDIV; i++) {
    const y = Math.round((i * (h - 1)) / VDIV) + 0.5;
    g.strokeStyle = i === VDIV / 2 || i === 0 || i === VDIV ? C.grid2 : C.grid;
    g.beginPath();
    g.moveTo(0, y);
    g.lineTo(w, y);
    g.stroke();
  }
  // minor ticks on center lines
  g.strokeStyle = C.grid2;
  const cy = Math.round(h / 2) + 0.5,
    cx = Math.round(w / 2) + 0.5;
  for (let i = 0; i <= HDIV * 5; i++) {
    const x = Math.round((i * (w - 1)) / (HDIV * 5)) + 0.5;
    g.beginPath();
    g.moveTo(x, cy - 3 * d);
    g.lineTo(x, cy + 3 * d);
    g.stroke();
  }
  for (let i = 0; i <= VDIV * 5; i++) {
    const y = Math.round((i * (h - 1)) / (VDIV * 5)) + 0.5;
    g.beginPath();
    g.moveTo(cx - 3 * d, y);
    g.lineTo(cx + 3 * d, y);
    g.stroke();
  }
}

interface Series {
  k: Channel;
  c: string;
  y: Float32Array;
}
function series(f: Frame): Series[] {
  const out: Series[] = [];
  if (show.a) out.push({ k: "a", c: C.l1, y: f.a });
  if (show.b) out.push({ k: "b", c: C.l2, y: f.b });
  if (show.ab) {
    const ab = new Float32Array(f.n);
    for (let i = 0; i < f.n; i++) ab[i] = (f.a[i] ?? 0) - (f.b[i] ?? 0);
    out.push({ k: "ab", c: C.ab, y: ab });
  }
  return out;
}

function voltsPerDiv(ser: Series[]): number {
  const fixed = +sel("vdiv").value;
  if (fixed) return fixed;
  let m = 1;
  for (const s of ser)
    for (const y of s.y) {
      const v = Math.abs(y);
      if (v > m) m = v;
    }
  for (const st of [5, 10, 20, 50, 100, 200, 500]) if (m <= st * (VDIV / 2) * 0.95) return st;
  return 500;
}

let view = { vdiv: 50, span: 0 },
  lastDraw = 0;
function drawTrace(): void {
  const resized = fit(traceCv);
  const g = ctx2d(traceCv),
    w = traceCv.width,
    h = traceCv.height,
    d = devicePixelRatio || 1;
  // persistence values are per 200 ms; scale the fade to the actual frame interval
  const now = performance.now(),
    el = Math.min(1000, now - (lastDraw || now - 200));
  lastDraw = now;
  const persistSel = +sel("persist").value;
  const persist = persistSel ? 1 - Math.pow(1 - persistSel, el / 200) : 0;
  if (persist > 0 && !resized) {
    g.globalCompositeOperation = "destination-out";
    g.fillStyle = `rgba(0,0,0,${persist})`;
    g.fillRect(0, 0, w, h);
    g.globalCompositeOperation = "source-over";
  } else g.clearRect(0, 0, w, h);
  const f = frame;
  if (!f || !f.n) return;
  const ser = series(f);
  const vdiv = voltsPerDiv(ser);
  const span = f.span || f.n * f.dt; // seconds shown
  view = { vdiv, span };
  const xs = (w - 1) / span,
    ys = (h - 1) / (vdiv * VDIV),
    y0 = h / 2;
  g.lineWidth = 1.6 * d;
  g.lineJoin = "round";
  const env = f.n > 2 * w; // more samples than pixels: draw a min/max envelope per column
  for (const s of ser) {
    g.strokeStyle = s.c;
    g.beginPath();
    if (env) {
      let col = -1,
        mn = 0,
        mx = 0;
      const flush = (): void => {
        if (col >= 0) {
          g.lineTo(col, y0 - mn * ys);
          if (mx !== mn) g.lineTo(col, y0 - mx * ys);
        }
      };
      for (let i = 0; i < f.n; i++) {
        const x = Math.round((f.t0 + i * f.dt) * xs),
          v = s.y[i] ?? 0;
        if (x !== col) {
          flush();
          if (col < 0) g.moveTo(x, y0 - v * ys);
          col = x;
          mn = mx = v;
        } else if (v < mn) mn = v;
        else if (v > mx) mx = v;
      }
      flush();
    } else {
      for (let i = 0; i < f.n; i++) {
        const x = (f.t0 + i * f.dt) * xs,
          y = y0 - (s.y[i] ?? 0) * ys;
        if (i) g.lineTo(x, y);
        else g.moveTo(x, y);
      }
    }
    g.stroke();
  }
  if (f.triggered) {
    // trigger marker
    g.fillStyle = f.sync_b ? C.l2 : C.l1;
    const ty = h / 2;
    g.beginPath();
    g.moveTo(0, ty - 5 * d);
    g.lineTo(7 * d, ty);
    g.lineTo(0, ty + 5 * d);
    g.fill();
  }
  const msdiv = (span * 1000) / HDIV;
  $("scale").innerHTML =
    `${vdiv} V/div &nbsp; ${msdiv >= 1 ? msdiv.toFixed(2) : (msdiv * 1000).toFixed(0) + " µ"}${msdiv >= 1 ? " ms" : "s"}/div<br>` +
    `${f.roll ? "ROLL" : f.triggered ? `TRIG ${f.sync_b ? "L2" : "L1"} ↑ 0 V` : "<span style='color:var(--bad)'>FREE RUN</span>"} &nbsp; ${f.n} pts`;
  drawCursor();
}

let mouse: number | null = null;
$("scopewrap").addEventListener("mousemove", (e) => {
  const r = traceCv.getBoundingClientRect();
  mouse = (e.clientX - r.left) / r.width;
  drawCursor();
});
$("scopewrap").addEventListener("mouseleave", () => {
  mouse = null;
  drawCursor();
});
function drawCursor(): void {
  const el = $("cursor"),
    f = frame;
  if (mouse === null || !f || !f.n) {
    el.innerHTML = "";
    return;
  }
  const t = mouse * view.span,
    i = Math.max(0, Math.min(f.n - 1, Math.round((t - f.t0) / f.dt)));
  const a = f.a[i],
    b = f.b[i];
  let html = `t = ${(t * 1000).toFixed(3)} ms<br>`;
  if (show.a) html += `<span class="c1">L1 ${fmt(a, 1)} V</span><br>`;
  if (show.b) html += `<span class="c2">L2 ${fmt(b, 1)} V</span><br>`;
  if (show.ab) html += `<span class="cab">L1−L2 ${fmt(a !== undefined && b !== undefined ? a - b : null, 1)} V</span>`;
  el.innerHTML = html;
}

function parseWave(buf: ArrayBuffer): Frame {
  const dv = new DataView(buf);
  if (dv.getUint32(0, true) !== 0x3157534c) throw new Error("bad wave magic");
  const n = dv.getUint32(8, true);
  return {
    n,
    dt: dv.getFloat32(12, true),
    t0: dv.getFloat32(16, true),
    triggered: !!(dv.getUint32(20, true) & 1),
    sync_b: !!(dv.getUint32(20, true) & 2),
    a: new Float32Array(buf, 32, n),
    b: new Float32Array(buf, 32 + 4 * n, n),
  };
}

// ---------- polling fallback (only while the stream is down) ----------
async function pollWave(): Promise<void> {
  if (!streaming && (running || single)) {
    try {
      const cyc = sel("cycles").value;
      const pts = Math.min(4096, Math.max(400, Math.round(traceCv.getBoundingClientRect().width * (devicePixelRatio || 1))));
      const r = await fetch(`/scope/wave?cycles=${cyc}&points=${pts}`, { cache: "no-store" });
      if (r.ok) {
        frame = parseWave(await r.arrayBuffer());
        lastOk = Date.now();
        drawTrace();
      }
      if (single && frame && frame.triggered) {
        single = false;
        setRun(false);
      }
    } catch {
      /* keep polling */
    }
  }
  setTimeout(() => void pollWave(), 200);
}

function setRun(on: boolean): void {
  running = on;
  const b = $("run");
  b.textContent = on ? "Run" : "Stop";
  b.classList.toggle("stopped", !on);
}
$("run").onclick = () => {
  single = false;
  setRun(!running);
};
$("single").onclick = () => {
  setRun(false);
  single = true;
};
document.querySelectorAll<HTMLElement>("[data-ch]").forEach((b) => {
  const ch = b.dataset["ch"];
  if (!isChannel(ch)) return;
  b.onclick = () => {
    show[ch] = !show[ch];
    b.classList.toggle("on", show[ch]);
    drawTrace();
  };
});
["vdiv", "cycles", "persist", "mode"].forEach(
  (id) =>
    ($(id).onchange = () => {
      const g = ctx2d(traceCv);
      g.clearRect(0, 0, traceCv.width, traceCv.height);
      drawTrace();
    }),
);
$("csv").onclick = () => {
  const f = frame;
  if (!f) return;
  let s = "t_s,l1_v,l2_v,l1_minus_l2_v\n";
  for (let i = 0; i < f.n; i++) {
    const a = f.a[i] ?? 0,
      b = f.b[i] ?? 0;
    s += `${(f.t0 + i * f.dt).toExponential(6)},${a.toFixed(3)},${b.toFixed(3)},${(a - b).toFixed(3)}\n`;
  }
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([s], { type: "text/csv" }));
  a.download = `linescope-${new Date().toISOString().replace(/[:.]/g, "-")}.csv`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
};

// ---------- metrics ----------
const ROWS: [string, LegKey, number, string][] = [
  ["RMS", "rms", 2, "V"],
  ["Fundamental", "fund", 2, "V"],
  ["Peak +", "pk_pos", 1, "V"],
  ["Peak −", "pk_neg", 1, "V"],
  ["Peak-peak", "vpp", 1, "V"],
  ["Crest factor", "crest", 3, ""],
  ["THD", "thd", 2, "%"],
  ["Cycle RMS min", "cyc_min", 2, "V"],
  ["Cycle RMS max", "cyc_max", 2, "V"],
];
function renderMetrics(m: Metrics): void {
  $("devname").textContent = m.name || "";
  const lk = $("lock");
  lk.textContent = m.locked ? `LOCKED ${m.sync || "L1"}` : "NO LOCK";
  lk.className = "pill " + (m.locked ? "ok" : "bad");
  $("freq").innerHTML = `${fmt(m.freq, 4)}<small>Hz</small>`;
  $("frange").textContent = m.freq_min !== null ? `cycle ${fmt(m.freq_min, 3)} … ${fmt(m.freq_max, 3)}` : " ";
  $("phase").innerHTML = `${fmt(m.phase, 2)}<small>°</small>`;
  $("cycles_n").textContent = `${m.cycles} cycles / interval`;
  $("rms_a").innerHTML = `${fmt(m.a.rms, 2)}<small>V</small>`;
  $("rms_b").innerHTML = `${fmt(m.b.rms, 2)}<small>V</small>`;
  $("rms_ab").innerHTML = `${fmt(m.ab.rms, 2)}<small>V</small>`;
  $("rng_a").textContent = `cycle ${fmt(m.a.cyc_min, 1)} … ${fmt(m.a.cyc_max, 1)}`;
  $("rng_b").textContent = `cycle ${fmt(m.b.cyc_min, 1)} … ${fmt(m.b.cyc_max, 1)}`;
  const ra = m.a.rms,
    rb = m.b.rms;
  const imb = fin(ra) && fin(rb) && ra + rb > 1 ? ra - rb : null;
  $("imb").textContent = imb === null ? " " : `leg imbalance L1−L2: ${imb >= 0 ? "+" : ""}${imb.toFixed(2)} V`;
  $("legtable").innerHTML = ROWS.map(
    ([label, k, d]) => `<tr><td>${label}</td><td>${fmt(m.a[k], d)}</td><td>${fmt(m.b[k], d)}</td><td>${fmt(m.ab[k], d)}</td></tr>`,
  ).join("");
  $("diag").textContent =
    `fs ${fmt(m.fs, 1)} Hz · clock ${fmt(m.ppm, 2)} ppm · gain ${fmt(m.gain_a, 2)}/${fmt(m.gain_b, 2)}${m.invert_b ? " (L2 inv)" : ""} · overruns ${m.overruns} · read errors ${m.read_errors} · seq ${m.seq}`;
  drawHarm();
}
async function pollMetrics(): Promise<void> {
  if (!streaming)
    try {
      const r = await fetch("/scope/metrics", { cache: "no-store" });
      if (r.ok) {
        metrics = (await r.json()) as Metrics;
        renderMetrics(metrics);
      }
    } catch {
      /* keep polling */
    }
  setTimeout(() => void pollMetrics(), 1000);
}

// ---------- harmonics ----------
function drawHarm(): void {
  const cv = canvas("harm");
  fit(cv);
  const g = ctx2d(cv),
    w = cv.width,
    h = cv.height,
    d = devicePixelRatio || 1;
  g.clearRect(0, 0, w, h);
  if (!metrics) return;
  const ha = metrics.a.h.slice(1),
    hb = metrics.b.h.slice(1); // H2..
  const n = Math.max(ha.length, 1),
    log = sel("hscale").value === "log";
  const padL = 34 * d,
    padB = 18 * d,
    padT = 8 * d,
    pw = w - padL - 6 * d,
    ph = h - padB - padT;
  let mx = 0.5;
  for (const v of ha.concat(hb)) if (fin(v) && v > mx) mx = v;
  mx = log ? 100 : Math.ceil(mx * 1.15 * 2) / 2;
  const lo = 0.01;
  const yOf = (v: number | null | undefined): number => {
    if (!fin(v) || v <= 0) return padT + ph;
    if (log) {
      const t = (Math.log10(Math.max(v, lo)) - Math.log10(lo)) / (Math.log10(mx) - Math.log10(lo));
      return padT + ph * (1 - t);
    }
    return padT + ph * (1 - v / mx);
  };
  g.font = `${10 * d}px ${css("--mono")}`;
  g.fillStyle = C.dim;
  g.strokeStyle = C.grid;
  g.lineWidth = 1;
  const ticks = log ? [0.01, 0.1, 1, 10, 100] : [0, mx / 4, mx / 2, (3 * mx) / 4, mx];
  g.textAlign = "right";
  g.textBaseline = "middle";
  for (const t of ticks) {
    const y = Math.round(t === 0 ? padT + ph : yOf(t)) + 0.5;
    g.beginPath();
    g.moveTo(padL, y);
    g.lineTo(w, y);
    g.stroke();
    g.fillText(String(t >= 1 || t === 0 ? +t.toFixed(1) : t), padL - 4 * d, y);
  }
  const bw = pw / n;
  g.textAlign = "center";
  g.textBaseline = "top";
  for (let i = 0; i < n; i++) {
    const x = padL + i * bw;
    const draw = (v: number | null | undefined, off: number, col: string): void => {
      const y = yOf(v);
      g.fillStyle = col;
      g.fillRect(x + bw * off, y, bw * 0.36, padT + ph - y);
    };
    draw(ha[i], 0.12, C.l1);
    draw(hb[i], 0.5, C.l2);
    if ((i + 2) % 2 === 1 || n < 14) {
      g.fillStyle = C.dim;
      g.fillText(String(i + 2), x + bw / 2, padT + ph + 4 * d);
    }
  }
}
$("hscale").onchange = drawHarm;

// ---------- trend ----------
async function pollTrend(): Promise<void> {
  if (!streaming)
    try {
      const r = await fetch("/scope/trend", { cache: "no-store" });
      if (r.ok) {
        const buf = await r.arrayBuffer(),
          dv = new DataView(buf);
        if (dv.getUint32(0, true) === 0x3154534c) {
          const n = dv.getUint32(4, true);
          drawTrend(new Float32Array(buf, 8, n), new Float32Array(buf, 8 + 4 * n, n), new Float32Array(buf, 8 + 8 * n, n));
        }
      }
    } catch {
      /* keep polling */
    }
  setTimeout(() => void pollTrend(), 1000);
}
// Nominal mains, which the trend keeps on its centre line.
const NOMINAL_V = 120,
  NOMINAL_F = 60;
// A range centred on `mid`, wide enough for every valid sample (and at least `minSpan`).
function range(arrs: Float32Array[], mid: number, minSpan: number): [number, number] {
  let dev = minSpan / 2;
  for (const a of arrs)
    for (const v of a)
      if (isFinite(v) && v > 0) dev = Math.max(dev, Math.abs(v - mid));
  const half = dev * 1.15;
  return [mid - half, mid + half];
}
function drawTrend(ra: Float32Array, rb: Float32Array, fq: Float32Array): void {
  const cv = canvas("trend");
  fit(cv);
  const g = ctx2d(cv),
    w = cv.width,
    h = cv.height,
    d = devicePixelRatio || 1;
  g.clearRect(0, 0, w, h);
  const n = ra.length;
  if (n < 2) return;
  const padL = 40 * d,
    padR = 52 * d,
    padT = 8 * d,
    padB = 18 * d,
    pw = w - padL - padR,
    ph = h - padT - padB;
  const [vlo, vhi] = range([ra, rb], NOMINAL_V, 2),
    [flo, fhi] = range([fq], NOMINAL_F, 0.02);
  const X = (i: number): number => padL + (pw * i) / (n - 1);
  g.font = `${10 * d}px ${css("--mono")}`;
  g.strokeStyle = C.grid;
  g.lineWidth = 1;
  g.textBaseline = "middle";
  for (let k = 0; k <= 4; k++) {
    const y = Math.round(padT + (ph * k) / 4) + 0.5;
    g.beginPath();
    g.moveTo(padL, y);
    g.lineTo(padL + pw, y);
    g.stroke();
    g.fillStyle = C.dim;
    g.textAlign = "right";
    g.fillText((vhi - ((vhi - vlo) * k) / 4).toFixed(1), padL - 4 * d, y);
    g.fillStyle = C.ok;
    g.textAlign = "left";
    g.fillText((fhi - ((fhi - flo) * k) / 4).toFixed(3), padL + pw + 4 * d, y);
  }
  // Centre line (120 V / 60 Hz): brighter, with a bold tick at both ends of the plot.
  {
    const y = Math.round(padT + ph / 2) + 0.5,
      tick = 10 * d;
    g.strokeStyle = C.grid2;
    g.lineWidth = 1;
    g.beginPath();
    g.moveTo(padL, y);
    g.lineTo(padL + pw, y);
    g.stroke();
    g.strokeStyle = C.dim;
    g.lineWidth = 2 * d;
    g.beginPath();
    g.moveTo(padL, y);
    g.lineTo(padL + tick, y);
    g.moveTo(padL + pw - tick, y);
    g.lineTo(padL + pw, y);
    g.stroke();
    g.lineWidth = 1;
  }
  const line = (arr: Float32Array, lo: number, hi: number, col: string, lw: number): void => {
    g.strokeStyle = col;
    g.lineWidth = lw * d;
    g.beginPath();
    let pen = false;
    for (let i = 0; i < n; i++) {
      const v = arr[i];
      if (v === undefined || !isFinite(v) || v <= 0) {
        pen = false;
        continue;
      }
      const y = padT + ph * (1 - (v - lo) / (hi - lo));
      if (pen) g.lineTo(X(i), y);
      else g.moveTo(X(i), y);
      pen = true;
    }
    g.stroke();
  };
  g.globalAlpha = 0.55;
  line(fq, flo, fhi, C.ok, 1);
  g.globalAlpha = 1;
  line(ra, vlo, vhi, C.l1, 1.4);
  line(rb, vlo, vhi, C.l2, 1.4);
  const secs = metrics && metrics.freq ? n / metrics.freq : n / 60;
  g.fillStyle = C.dim;
  g.textAlign = "left";
  g.textBaseline = "top";
  g.fillText(`−${secs.toFixed(0)} s`, padL, padT + ph + 4 * d);
  g.textAlign = "right";
  g.fillText("now", padL + pw, padT + ph + 4 * d);
}

// ---------- live stream ----------
// GET /scope/stream is one long chunked response of `u32 magic | u32 len | payload` messages (see linescope.cpp).
// Samples go into a client-side ring; every animation frame we trigger on L1 (L2 if L1 is absent) and cut a
// fresh frame out of it.
const BUF = 1 << 18,
  M = BUF - 1; // ~5.4 s at 48 kHz
const ra_ = new Float32Array(BUF),
  rb_ = new Float32Array(BUF);
let total = 0,
  validFrom = 0,
  srate = 0,
  streaming = false,
  streamGen = 0,
  streamAbort: AbortController | null = null;
let gaps = 0,
  bytesIn = 0,
  kbps = 0,
  kbpsAt = performance.now(),
  drawnTotal = -1;
let tA = new Float32Array(1200),
  tB = new Float32Array(1200),
  tF = new Float32Array(1200),
  tHead = 0,
  tCount = 0,
  trendDirty = false;

function onMsg(magic: number, p: Uint8Array): void {
  const dv = new DataView(p.buffer, p.byteOffset, p.byteLength);
  lastOk = Date.now();
  if (magic === 0x3148534c) {
    // LSH1 hello
    srate = dv.getFloat32(8, true);
    const cap = Math.max(60, dv.getUint32(12, true));
    tA = new Float32Array(cap);
    tB = new Float32Array(cap);
    tF = new Float32Array(cap);
    tHead = tCount = 0;
    total = validFrom = 0;
    drawnTotal = -1;
    streaming = true;
  } else if (magic === 0x3153534c) {
    // LSS1 samples
    const flags = dv.getUint32(0, true),
      scale = dv.getFloat32(8, true),
      n = dv.getUint32(12, true);
    srate = dv.getFloat32(4, true);
    if (flags & 1) {
      gaps++;
      validFrom = total;
    }
    for (let i = 0, o = 16; i < n; i++, o += 4) {
      const k = (total + i) & M;
      ra_[k] = dv.getInt16(o, true) * scale;
      rb_[k] = dv.getInt16(o + 2, true) * scale;
    }
    total += n;
  } else if (magic === 0x3254534c) {
    // LST2 trend entries
    const n = dv.getUint32(0, true),
      cap = tA.length;
    for (let i = 0, o = 4; i < n; i++, o += 12) {
      tA[tHead] = dv.getFloat32(o, true);
      tB[tHead] = dv.getFloat32(o + 4, true);
      tF[tHead] = dv.getFloat32(o + 8, true);
      tHead = (tHead + 1) % cap;
      if (tCount < cap) tCount++;
    }
    trendDirty = true;
  } else if (magic === 0x314d534c) {
    // LSM1 metrics JSON
    const m = JSON.parse(new TextDecoder().decode(p)) as Metrics;
    metrics = m;
    renderMetrics(m);
  }
}

async function stream(): Promise<void> {
  const gen = ++streamGen;
  if (streamAbort) streamAbort.abort();
  const ctl = (streamAbort = new AbortController());
  try {
    const r = await fetch(`/scope/stream?rate=${sel("srate").value}`, { cache: "no-store", signal: ctl.signal });
    if (!r.ok || !r.body) throw new Error(`HTTP ${r.status}`);
    const reader = r.body.getReader();
    let pend: Uint8Array = new Uint8Array(0);
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      bytesIn += value.length;
      if (pend.length) {
        const m = new Uint8Array(pend.length + value.length);
        m.set(pend);
        m.set(value, pend.length);
        pend = m;
      } else pend = value;
      let off = 0;
      while (pend.length - off >= 8) {
        const dv = new DataView(pend.buffer, pend.byteOffset + off, 8),
          len = dv.getUint32(4, true);
        if (pend.length - off - 8 < len) break;
        onMsg(dv.getUint32(0, true), pend.subarray(off + 8, off + 8 + len));
        off += 8 + len;
      }
      pend = pend.slice(off);
    }
  } catch {
    /* fall through to retry */
  }
  if (gen !== streamGen) return; // replaced by a newer stream()
  streaming = false;
  setTimeout(() => {
    if (gen === streamGen) void stream();
  }, 3000);
}
$("srate").onchange = () => void stream();

// Cut the newest displayable window out of the ring: in trigger mode the last rising zero crossing
// (armed below -10 V, like the device) that still has a full window after it, otherwise the newest samples.
// Triggers on the device's sync leg first and falls back to the other one if it has no crossing.
function cutFrame(): Frame | null {
  if (!srate || total < 2) return null;
  const f0 = metrics && metrics.freq !== null && metrics.freq > 40 && metrics.freq < 70 ? metrics.freq : 60;
  const roll = sel("mode").value === "roll",
    span = +sel("cycles").value / f0;
  const oldest = Math.max(validFrom, total - BUF + 1);
  const len = Math.min(Math.ceil(span * srate) + 1, total - oldest);
  if (len < 2) return null;
  let start = total - len,
    t0 = 0,
    triggered = false,
    sync_b = false;
  if (!roll) {
    const hi = total - len,
      lo = Math.max(oldest + 1, Math.floor(hi - (2.5 * srate) / f0));
    const order = metrics && metrics.sync === "L2" ? [true, false] : [false, true];
    for (const useB of order) {
      const r = useB ? rb_ : ra_;
      let armed = false,
        found = -1;
      for (let i = lo; i <= hi; i++) {
        const prev = r[(i - 1) & M] ?? 0,
          cur = r[i & M] ?? 0;
        if (prev < -10) armed = true;
        if (armed && prev < 0 && cur >= 0) {
          found = i - 1 + prev / (prev - cur);
          armed = false;
        }
      }
      if (found >= 0) {
        start = Math.ceil(found);
        t0 = (start - found) / srate;
        triggered = true;
        sync_b = useB;
        break;
      }
    }
  }
  const a = new Float32Array(len),
    b = new Float32Array(len);
  for (let i = 0; i < len; i++) {
    const k = (start + i) & M;
    a[i] = ra_[k] ?? 0;
    b[i] = rb_[k] ?? 0;
  }
  return { n: len, dt: 1 / srate, t0, span, triggered, sync_b, roll, a, b };
}

let trendDrawn = 0;
function animate(ts: number): void {
  requestAnimationFrame(animate);
  if (!streaming) return;
  if ((running || single) && total !== drawnTotal) {
    const f = cutFrame();
    if (f) {
      drawnTotal = total;
      frame = f;
      drawTrace();
      if (single && f.triggered) {
        single = false;
        setRun(false);
      }
    }
  }
  if (trendDirty && ts - trendDrawn > 100) {
    trendDirty = false;
    trendDrawn = ts;
    const cap = tA.length,
      first = (tHead - tCount + cap) % cap,
      a = new Float32Array(tCount),
      b = new Float32Array(tCount),
      f = new Float32Array(tCount);
    for (let i = 0; i < tCount; i++) {
      const k = (first + i) % cap;
      a[i] = tA[k] ?? 0;
      b[i] = tB[k] ?? 0;
      f[i] = tF[k] ?? 0;
    }
    drawTrend(a, b, f);
  }
}

// ---------- status ----------
setInterval(() => {
  const el = $("age");
  if (!lastOk) {
    el.textContent = "connecting…";
    el.className = "pill";
    return;
  }
  const age = (Date.now() - lastOk) / 1000;
  el.textContent = age >= 2 ? `stale ${age.toFixed(0)} s` : streaming ? `live · ${(srate / 1000).toFixed(0)} kHz` : "polling";
  el.className = "pill " + (age >= 2 ? "bad" : streaming ? "ok" : "");
  const t = performance.now();
  if (t - kbpsAt >= 1000) {
    kbps = bytesIn / (t - kbpsAt);
    bytesIn = 0;
    kbpsAt = t;
  }
  $("sdiag").textContent = streaming ? `stream ${fmt(srate / 1000, 1)} kHz · ${kbps.toFixed(0)} kB/s · gaps ${gaps}` : "stream down, polling";
}, 500);

window.addEventListener("resize", () => {
  drawGrid();
  drawTrace();
  drawHarm();
});
drawGrid();
setRun(true);
void stream();
requestAnimationFrame(animate);
void pollWave();
void pollMetrics();
void pollTrend();

export {};
