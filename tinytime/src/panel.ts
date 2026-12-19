// The control panel's script (panel.html). CMakeLists.txt type-strips it with
// esbuild and inlines it into the page it embeds in the firmware.

// /status, as status.c writes it: only the parts the panel shows
interface SourceStats {
  name: string;
  stddev_ns?: number | null;
}
interface Status {
  version: string;
  uptime_s: number;
  clock: {
    locked: boolean;
    pps_present: boolean;
    offset_ns: number;
    freq_ppb: number;
    steps: number;
  };
  sources: SourceStats[];
  gnss?: {
    fix?: boolean;
    used?: number;
    clock?: { time_accuracy_ns: number };
    hardware?: { antenna: string };
    survey?: {
      active: boolean;
      valid: boolean;
      duration_s: number;
      observations: number;
      accuracy_m: number;
    };
    timing_mode?: {
      mode: string;
      survey_min_duration_s: number;
      survey_accuracy_limit_mm: number;
    };
    last_config?: { id: number; acknowledged: boolean; age_s: number | null };
  };
}

// SHA-256 and HMAC-SHA256. WebCrypto needs a secure context, which plain
// HTTP to the device is not.
const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

// Typed-array reads with an index known to be in range (the loops below)
const at = (a: Uint32Array, i: number): number => a[i] ?? 0;

function sha256(msg: Uint8Array): Uint8Array {
  const len = msg.length,
    n = ((len + 9 + 63) >> 6) << 6,
    b = new Uint8Array(n);
  b.set(msg);
  b[len] = 0x80;
  const dv = new DataView(b.buffer);
  dv.setUint32(n - 8, Math.floor(len / 0x20000000));
  dv.setUint32(n - 4, len << 3);
  const h = new Uint32Array([
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
  ]);
  const w = new Uint32Array(64),
    r = (x: number, s: number): number => (x >>> s) | (x << (32 - s));
  for (let o = 0; o < n; o += 64) {
    for (let i = 0; i < 16; i++) w[i] = dv.getUint32(o + 4 * i);
    for (let i = 16; i < 64; i++) {
      const s0 = r(at(w, i - 15), 7) ^ r(at(w, i - 15), 18) ^ (at(w, i - 15) >>> 3);
      const s1 = r(at(w, i - 2), 17) ^ r(at(w, i - 2), 19) ^ (at(w, i - 2) >>> 10);
      w[i] = at(w, i - 16) + s0 + at(w, i - 7) + s1;
    }
    let a = at(h, 0),
      bb = at(h, 1),
      c = at(h, 2),
      d = at(h, 3),
      e = at(h, 4),
      f = at(h, 5),
      g = at(h, 6),
      hh = at(h, 7);
    for (let i = 0; i < 64; i++) {
      const t1 = hh + (r(e, 6) ^ r(e, 11) ^ r(e, 25)) + ((e & f) ^ (~e & g)) + at(K, i) + at(w, i);
      const t2 = (r(a, 2) ^ r(a, 13) ^ r(a, 22)) + ((a & bb) ^ (a & c) ^ (bb & c));
      hh = g;
      g = f;
      f = e;
      e = (d + t1) >>> 0;
      d = c;
      c = bb;
      bb = a;
      a = (t1 + t2) >>> 0;
    }
    h[0] = at(h, 0) + a;
    h[1] = at(h, 1) + bb;
    h[2] = at(h, 2) + c;
    h[3] = at(h, 3) + d;
    h[4] = at(h, 4) + e;
    h[5] = at(h, 5) + f;
    h[6] = at(h, 6) + g;
    h[7] = at(h, 7) + hh;
  }
  const out = new Uint8Array(32);
  for (let i = 0; i < 8; i++) new DataView(out.buffer).setUint32(4 * i, at(h, i));
  return out;
}
const enc = (s: string): Uint8Array => new TextEncoder().encode(s);
const hex = (b: Uint8Array): string => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
function hmac(key: Uint8Array, msg: Uint8Array): Uint8Array {
  const k = key.length > 64 ? sha256(key) : key;
  const kk = new Uint8Array(64);
  kk.set(k);
  const ip = kk.map((x) => x ^ 0x36),
    op = kk.map((x) => x ^ 0x5c);
  const inner = sha256(new Uint8Array([...ip, ...msg]));
  return sha256(new Uint8Array([...op, ...inner]));
}

// Status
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
const ns = (v: number | null | undefined): string =>
  v == null
    ? "–"
    : Math.abs(v) >= 1e6
      ? (v / 1e6).toFixed(3) + " ms"
      : Math.abs(v) >= 1e3
        ? (v / 1e3).toFixed(2) + " µs"
        : Math.round(v) + " ns";
const dur = (s: number | null | undefined): string =>
  s == null ? "–" : s >= 3600 ? (s / 3600).toFixed(1) + " h" : s >= 60 ? Math.round(s / 60) + " min" : s + " s";
const pill = (text: string | number, cls: string): string => `<span class="pill ${cls}">${text}</span>`;

async function refresh(): Promise<void> {
  let d: Status;
  try {
    d = (await (await fetch("/status", { cache: "no-store" })).json()) as Status;
  } catch {
    $("version").textContent = "unreachable";
    return;
  }
  const c = d.clock,
    g = d.gnss || {},
    pps = d.sources.find((s) => s.name === "PPS"),
    raw = d.sources.find((s) => s.name === "PPS_raw");
  $("version").textContent = "version " + d.version;
  $("lock").innerHTML = c.locked ? pill("locked", "ok") : c.pps_present ? pill("acquiring", "warn") : pill("no PPS", "bad");
  $("offset").textContent = ns(c.offset_ns);
  $("stddev").textContent = ns(pps?.stddev_ns);
  $("stddev_raw").textContent = ns(raw?.stddev_ns);
  $("freq").textContent = (c.freq_ppb / 1000).toFixed(3) + " ppm";
  $("steps").textContent = String(c.steps);
  $("uptime").textContent = dur(Math.round(d.uptime_s));

  $("fix").innerHTML = g.fix ? pill("yes", "ok") : pill("no", "bad");
  $("sats").textContent = g.used != null ? String(g.used) : "–";
  $("tacc").textContent = g.clock ? ns(g.clock.time_accuracy_ns) : "–";
  $("antenna").textContent = g.hardware ? g.hardware.antenna : "–";
  const tm = g.timing_mode;
  $("tmode").innerHTML = !tm
    ? "–"
    : tm.mode === "fixed"
      ? pill("fixed", "ok")
      : tm.mode === "survey-in"
        ? pill("survey-in", "warn")
        : pill(tm.mode, "bad");
  const lc = g.last_config;
  $("lastcfg").innerHTML = !lc
    ? "–"
    : (lc.acknowledged ? pill("ACK", "ok") : pill("NAK", "bad")) +
      ` CFG 0x${lc.id.toString(16).padStart(2, "0")}, ${dur(Math.round(lc.age_s ?? 0))} ago`;

  const sv = g.survey;
  $("svin").innerHTML = !sv ? "–" : sv.valid ? pill("done", "ok") : sv.active ? pill("running", "warn") : pill("idle", "bad");
  $("svin_dur").textContent = sv ? dur(sv.duration_s) : "–";
  $("svin_obs").textContent = sv ? String(sv.observations) : "–";
  $("svin_acc").textContent = sv && sv.observations ? sv.accuracy_m.toFixed(3) + " m" : "–";
  $("svin_target").textContent =
    tm && tm.mode === "survey-in"
      ? `≥ ${dur(tm.survey_min_duration_s)}, ≤ ${(tm.survey_accuracy_limit_mm / 1000).toFixed(3)} m`
      : "–";
  const prog = $t("svin_prog", HTMLProgressElement);
  const showProg = sv && sv.active && tm && tm.survey_min_duration_s ? { sv, tm } : null;
  prog.hidden = !showProg;
  if (showProg) prog.value = Math.min(1, showProg.sv.duration_s / showProg.tm.survey_min_duration_s);
}

// Control
async function act(action: string, button: HTMLButtonElement): Promise<void> {
  const res = $("result"),
    pw = $t("pw", HTMLInputElement).value;
  if (!pw) {
    res.innerHTML = pill("enter the password", "bad");
    return;
  }
  if (action === "reboot" && !confirm("Reboot tinytime? NTP and PTP stop for about 30 s.")) return;
  let body = "action=" + action;
  if (action === "survey") {
    const acc = Math.round(parseFloat($t("acc_m", HTMLInputElement).value) * 1000);
    body += "&min_dur=" + parseInt($t("min_dur", HTMLInputElement).value, 10) + "&acc_limit_mm=" + acc;
  }
  button.disabled = true;
  try {
    const nonce = (await (await fetch("/ota/nonce", { cache: "no-store" })).text()).trim();
    const auth = hex(hmac(enc(pw), enc(nonce + ":" + hex(sha256(enc(body))))));
    const r = await fetch("/control", {
      method: "POST",
      body,
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Tinytime-Nonce": nonce,
        "X-Tinytime-Auth": auth,
      },
    });
    const text = (await r.text()).trim();
    res.innerHTML = (r.ok ? pill("ok", "ok") : pill(r.status, "bad")) + " " + action + ": " + text;
  } catch (e) {
    res.innerHTML = pill("error", "bad") + " " + String(e);
  } finally {
    button.disabled = false;
  }
}
document.querySelectorAll<HTMLButtonElement>("button[data-action]").forEach((b) =>
  b.addEventListener("click", () => void act(b.dataset["action"] ?? "", b)),
);
void refresh();
setInterval(() => void refresh(), 2000);

export {};
