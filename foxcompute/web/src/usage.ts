// How busy the machines were, and which claims were on them: a chart for each machine,
// with its claims below on the same time axis.

import { byId, call, el, when, type Child } from "./dom";

interface UsageClaim {
	id: string;
	token: string;
	agent: string;
	purpose: string;
	node: string;
	threads: number;
	memory_gb: number;
	gpu?: boolean;
	local?: boolean; // only announced
	start: string;
	end?: string; // left out while it lasts
}
type Series = (number | null)[]; // null while the machine was off
interface NodeUsage {
	name: string;
	threads: number;
	total_gb: number;
	cpu: Series;
	cpu_peak: Series;
	memory_gb: Series;
	gpu?: Series;
}
interface Usage {
	from: string;
	to: string;
	step_s: number;
	nodes: NodeUsage[];
	claims: UsageClaim[];
}

function isUsage(v: unknown): v is Usage {
	return typeof v === "object" && v !== null && "nodes" in v && Array.isArray(v.nodes) && "claims" in v && Array.isArray(v.claims);
}

const ranges = [
	{ hours: 6, label: "6 hours" },
	{ hours: 24, label: "24 hours" },
	{ hours: 168, label: "7 days" },
	{ hours: 720, label: "30 days" },
];

interface Metric {
	label: string;
	unit: string;
	total: (n: NodeUsage) => number;
	used: (n: NodeUsage) => Series;
	peak?: (n: NodeUsage) => Series;
	// What a claim requested of it; left out if claims don't say
	requested?: (c: UsageClaim) => number;
}

const cpu: Metric = {
	label: "CPU",
	unit: "threads",
	total: (n) => n.threads,
	used: (n) => n.cpu.map((v) => (v === null ? null : (v / 100) * n.threads)),
	peak: (n) => n.cpu_peak.map((v) => (v === null ? null : (v / 100) * n.threads)),
	requested: (c) => c.threads,
};
const metrics: Metric[] = [
	cpu,
	{
		label: "Memory",
		unit: "GB",
		total: (n) => n.total_gb,
		used: (n) => n.memory_gb,
		requested: (c) => c.memory_gb,
	},
	{ label: "GPU", unit: "% busy", total: () => 100, used: (n) => n.gpu ?? [] },
];

let hours = 24;
let metric = cpu;
let data: Usage | null = null;

function amount(v: number): string {
	return v >= 10 ? v.toFixed(0) : String(Number(v.toFixed(1)));
}

function average(s: Series): number | null {
	const known = s.filter((v) => v !== null);
	return known.length === 0 ? null : known.reduce((a, b) => a + b, 0) / known.length;
}

function duration(ms: number): string {
	const minutes = Math.round(ms / 60000);
	return minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
}

// A claim with its times as numbers
interface Bar {
	claim: UsageClaim;
	start: number;
	end: number;
}

function barsOf(u: Usage, node: string): Bar[] {
	const now = Date.parse(u.to);
	return u.claims.filter((c) => c.node === node).map((claim) => ({ claim, start: Date.parse(claim.start), end: claim.end === undefined ? now : Date.parse(claim.end) }));
}

// The average of what was requested between two times
function requestedBetween(bars: Bar[], of: (c: UsageClaim) => number, from: number, to: number): number {
	return bars.reduce((sum, b) => sum + of(b.claim) * Math.max(0, Math.min(b.end, to) - Math.max(b.start, from)), 0) / Math.max(1, to - from);
}

// Claims that overlap go below each other
function lanes(bars: Bar[]): Bar[][] {
	const out: Bar[][] = [];
	for (const b of bars) {
		const free = out.find((lane) => (lane.at(-1)?.end ?? 0) <= b.start);
		if (free === undefined) out.push([b]);
		else free.push(b);
	}
	return out;
}

function svg(tag: string, attributes: Record<string, string | number>, ...children: (Node | string)[]): SVGElement {
	const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
	for (const [k, v] of Object.entries(attributes)) e.setAttribute(k, String(v));
	e.append(...children);
	return e;
}

// Round times for the axis, in the browser's time zone
function ticks(from: number, to: number, most: number): { at: number; label: string }[] {
	const hour = 3600_000;
	const step = [1, 2, 3, 6, 12, 24, 48, 120, 240].find((h) => (to - from) / (h * hour) <= most) ?? 240;
	const at = new Date(from);
	at.setHours(0, 0, 0, 0);
	const out: { at: number; label: string }[] = [];
	while (at.getTime() <= to) {
		if (at.getTime() >= from) {
			const midnight = at.getHours() === 0;
			out.push({ at: at.getTime(), label: midnight ? at.toLocaleDateString([], { month: "short", day: "numeric" }) : at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) });
		}
		// Not by adding milliseconds, for the days when clocks change
		at.setHours(at.getHours() + step);
	}
	return out;
}

const left = 34;
const right = 10;
const top = 8;
const plot = 96;
const lane = 20;
const axis = 24;

let measure: CanvasRenderingContext2D | null = null;
function textWidth(s: string): number {
	if (measure === null) {
		measure = document.createElement("canvas").getContext("2d");
		if (measure !== null) measure.font = "11px system-ui, sans-serif";
	}
	return measure?.measureText(s).width ?? s.length * 7;
}

interface Row {
	key: string; // class of its mark, "" for none
	value: string;
	label: string;
}

const tip = el("div", "tip");
tip.hidden = true;

function showTip(x: number, y: number, title: string, rows: Row[], more = ""): void {
	tip.replaceChildren(el("div", "dim", title),
		...rows.map((r) => el("div", "tip-row", el("span", `key ${r.key}`), el("strong", "", r.value), el("span", "dim", r.label))),
		...(more === "" ? [] : [el("div", "dim", more)]));
	tip.hidden = false;
	const box = tip.getBoundingClientRect();
	const width = document.documentElement.clientWidth;
	tip.style.left = `${Math.max(8, x + 14 + box.width > width - 8 ? x - 14 - box.width : x + 14)}px`;
	tip.style.top = `${Math.max(8, Math.min(y + 14, window.innerHeight - box.height - 8))}px`;
}

function claimRequest(c: UsageClaim): string {
	return `${c.threads} threads, ${amount(c.memory_gb)} GB${c.gpu === true ? ", GPU" : ""}${c.local === true ? ", outside of foxcompute" : ""}`;
}

function chart(u: Usage, n: NodeUsage, width: number): SVGElement {
	const from = Date.parse(u.from);
	const to = Date.parse(u.to);
	const step = u.step_s * 1000;
	const total = metric.total(n);
	const used = metric.used(n);
	const peak = metric.peak?.(n);
	const bars = barsOf(u, n.name);
	const rows = lanes(bars);
	const inner = width - left - right;
	const bottom = top + plot;
	const lanesTop = bottom + (rows.length > 0 ? 6 : 0);
	const axisTop = lanesTop + rows.length * lane;
	const height = axisTop + axis;
	const x = (t: number): number => left + ((Math.min(Math.max(t, from), to) - from) / (to - from)) * inner;
	const y = (v: number): number => bottom - (Math.min(v, total) / total) * plot;
	// Where the number of a step goes: its middle, but the last one isn't over yet
	const middle = (i: number): number => Math.min(from + (i + 0.5) * step, to);

	const s = svg("svg", { width, height, viewBox: `0 0 ${width} ${height}`, tabindex: 0, role: "img", "aria-label": `${metric.label} of ${n.name}. The arrow keys move through it, and the table below has the numbers.` });
	for (const v of [0, total / 2, total]) {
		s.append(svg("line", { class: v === 0 ? "base" : "gridline", x1: left, x2: width - right, y1: y(v), y2: y(v) }),
			svg("text", { x: left - 6, y: y(v) + 4, "text-anchor": "end" }, amount(v)));
	}
	for (const t of ticks(from, to, Math.max(2, Math.floor(inner / 80)))) {
		const at = x(t.at);
		const half = textWidth(t.label) / 2;
		s.append(svg("line", { class: "gridline", x1: at, x2: at, y1: top, y2: axisTop }));
		if (at - half >= 0 && at + half <= width) s.append(svg("text", { x: at, y: axisTop + 18, "text-anchor": "middle" }, t.label));
	}

	// Parts without gaps, as a machine can be off in between
	let part: string[] = [];
	let first = 0;
	const close = (): void => {
		const last = part.at(-1)?.split(",")[0];
		if (part.length === 1) part.push(`${Number(last) + 1},${part[0]?.split(",")[1] ?? 0}`);
		if (last !== undefined) {
			s.append(svg("path", { class: "used-area", d: `M${first},${bottom}L${part.join("L")}L${last},${bottom}Z` }), svg("path", { class: "used-line", d: `M${part.join("L")}` }));
		}
		part = [];
	};
	used.forEach((v, i) => {
		if (v === null) {
			close();
			return;
		}
		const at = x(middle(i));
		if (part.length === 0) first = at;
		part.push(`${at.toFixed(1)},${y(v).toFixed(1)}`);
	});
	close();

	const requested = metric.requested;
	if (requested !== undefined && bars.length > 0) {
		// Changes only where a claim starts or ends. Where a step is long, it is averaged over
		// that instead, as what is used is
		const changes = u.step_s <= 240 ? bars.flatMap((b) => [b.start, b.end]) : used.map((_, i) => from + i * step);
		const edges = [...new Set([from, to, ...changes])].filter((t) => t >= from && t <= to).sort((a, b) => a - b);
		let d = "";
		edges.forEach((t, i) => {
			const next = edges[i + 1];
			if (next === undefined) return;
			const v = y(requestedBetween(bars, requested, t, next)).toFixed(1);
			d += `${d === "" ? "M" : "L"}${x(t).toFixed(1)},${v}L${x(next).toFixed(1)},${v}`;
		});
		s.append(svg("path", { class: "requested-line", d }));
	}

	const marks = new Map<EventTarget, Bar>();
	rows.forEach((row, i) => {
		for (const b of row) {
			const at = x(b.start);
			const w = Math.max(3, x(b.end) - at - 2); // 2 between neighbors
			const mark = svg("rect", { class: "claim", x: at, y: lanesTop + i * lane + 2, width: w, height: lane - 4, rx: Math.min(4, w / 2) });
			marks.set(mark, b);
			s.append(mark);
			if (textWidth(b.claim.agent) + 12 <= w) s.append(svg("text", { class: "claim-name", x: at + 6, y: lanesTop + i * lane + 14 }, b.claim.agent));
		}
	});

	const cross = svg("line", { class: "cross", y1: top, y2: axisTop, visibility: "hidden" });
	s.append(cross);
	let at = used.length - 1;
	const readout = (px: number, py: number): void => {
		const t = middle(at);
		const start = from + at * step;
		const end = Math.min(start + step, to);
		const on = bars.filter((b) => b.start < end && b.end > start);
		const v = used[at] ?? null;
		const top = peak?.[at] ?? null;
		cross.setAttribute("x1", String(x(t)));
		cross.setAttribute("x2", String(x(t)));
		cross.setAttribute("visibility", "visible");
		showTip(px, py, when(new Date(t).toISOString()), [
			{ key: "used", value: v === null ? "Off" : amount(v), label: v === null ? "" : `${metric.unit}${metric.requested === undefined ? "" : " used"}${top === null ? "" : `, ${amount(top)} at most`}` },
			...(requested === undefined ? [] : [{ key: "requested", value: amount(requestedBetween(bars, requested, start, end)), label: `${metric.unit} requested` }]),
			...on.slice(0, 6).map((b) => ({ key: "", value: b.claim.agent, label: claimRequest(b.claim) })),
		], on.length > 6 ? `and ${on.length - 6} more` : "");
	};
	const hide = (): void => {
		tip.hidden = true;
		cross.setAttribute("visibility", "hidden");
	};
	s.addEventListener("pointermove", (e) => {
		const bar = e.target === null ? undefined : marks.get(e.target);
		if (bar !== undefined) {
			const c = bar.claim;
			cross.setAttribute("visibility", "hidden");
			showTip(e.clientX, e.clientY, `${when(c.start)}, ${c.end === undefined ? `${duration(bar.end - bar.start)} so far` : duration(bar.end - bar.start)}`,
				[{ key: "requested", value: c.agent, label: claimRequest(c) }], c.purpose);
			return;
		}
		const box = s.getBoundingClientRect();
		// The page shrinks the chart where it doesn't fit
		const t = from + (((e.clientX - box.left) * (width / box.width) - left) / inner) * (to - from);
		at = Math.max(0, Math.min(used.length - 1, Math.floor((t - from) / step)));
		readout(e.clientX, e.clientY);
	});
	s.addEventListener("pointerleave", hide);
	s.addEventListener("blur", hide);
	const byKey = (): void => {
		const box = s.getBoundingClientRect();
		readout(box.left + x(middle(at)) * (box.width / width), box.top + top);
	};
	s.addEventListener("focus", () => {
		if (s.matches(":focus-visible")) byKey();
	});
	s.addEventListener("keydown", (e) => {
		if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
		e.preventDefault();
		at = Math.max(0, Math.min(used.length - 1, at + (e.key === "ArrowLeft" ? -1 : 1)));
		byKey();
	});
	return s;
}

interface Summary {
	used: number | null;
	peak: number | null;
	requested: number | null;
}

function summary(u: Usage, n: NodeUsage): Summary {
	const used = metric.used(n);
	const known = (metric.peak?.(n) ?? used).filter((v) => v !== null);
	return {
		used: average(used),
		peak: known.length === 0 ? null : known.reduce((a, b) => Math.max(a, b)),
		requested: metric.requested === undefined ? null : requestedBetween(barsOf(u, n.name), metric.requested, Date.parse(u.from), Date.parse(u.to)),
	};
}

function table(caption: string, head: string[], rows: string[][]): HTMLElement {
	return el("div", "scroll", el("table", "", el("caption", "", caption),
		el("thead", "", el("tr", "", ...head.map((h) => el("th", "", h)))),
		el("tbody", "", ...rows.map((r) => el("tr", "", ...r.map((c) => el("td", "", c)))))));
}

let tablesOpen = false;

function tables(u: Usage, nodes: NodeUsage[]): HTMLElement {
	const text = (v: number | null): string => (v === null ? "–" : amount(v));
	const details = document.createElement("details");
	details.open = tablesOpen;
	details.addEventListener("toggle", () => {
		tablesOpen = details.open;
	});
	details.append(el("summary", "", "As tables"),
		table(`${metric.label} in ${metric.unit}`, ["Machine", "Has", "Used on average", "Peak", ...(metric.requested === undefined ? [] : ["Requested on average"])],
			nodes.map((n) => {
				const s = summary(u, n);
				return [n.name, amount(metric.total(n)), text(s.used), text(s.peak), ...(metric.requested === undefined ? [] : [text(s.requested)])];
			})),
		table("Claims, the newest first", ["Machine", "Agent", "Purpose", "Requested", "From", "For"],
			[...u.claims].reverse().map((c) => [c.node, c.agent, c.purpose, claimRequest(c), when(c.start),
				c.end === undefined ? `${duration(Date.parse(u.to) - Date.parse(c.start))} so far` : duration(Date.parse(c.end) - Date.parse(c.start))])));
	return details;
}

function choice<T>(label: string, all: T[], name: (t: T) => string, current: () => T, pick: (t: T) => void): HTMLElement {
	const buttons = all.map((t) => {
		const b = document.createElement("button");
		b.textContent = name(t);
		b.className = "small";
		b.setAttribute("aria-pressed", String(t === current()));
		b.addEventListener("click", () => {
			buttons.forEach((other) => {
				other.setAttribute("aria-pressed", String(other === b));
			});
			pick(t);
		});
		return b;
	});
	const group = el("div", "choice", ...buttons);
	group.setAttribute("role", "group");
	group.setAttribute("aria-label", label);
	return group;
}

const charts = el("div", "charts");

function draw(): void {
	const u = data;
	if (u === null) return;
	tip.hidden = true;
	const nodes = u.nodes.filter((n) => metric.used(n).some((v) => v !== null));
	if (nodes.length === 0) {
		charts.replaceChildren(el("p", "dim", metric.label === "GPU" ? "No machine told how busy its GPU was." : "Nothing was recorded in this time."));
		return;
	}
	const legend = el("div", "row small",
		el("span", "", el("span", "key used"), metric.requested === undefined ? "Busy" : "Used by everything on the machine"),
		metric.requested === undefined ? null : el("span", "", el("span", "key requested"), "Requested by claims"),
		el("span", "", el("span", "key claim"), "A claim, from start to end"));
	const cards = nodes.map(() => el("div", "usage"));
	charts.replaceChildren(legend, ...cards, tables(u, nodes));
	// Of a card, as that of charts includes its padding
	const width = Math.max(260, cards[0]?.clientWidth ?? 0);
	nodes.forEach((n, i) => {
		const s = summary(u, n);
		const parts: Child[] = [];
		if (s.used !== null) parts.push(`${amount(s.used)} of ${amount(metric.total(n))} ${metric.unit} on average`);
		if (s.peak !== null) parts.push(`${amount(s.peak)} at most`);
		if (s.requested !== null) parts.push(`${amount(s.requested)} requested on average`);
		cards[i]?.append(el("div", "head", el("h3", "", n.name), el("span", "small dim", parts.join(" · "))), chart(u, n, width));
	});
}

export function startUsage(fail: (err: unknown) => void): void {
	let latest = 0;
	const load = async (): Promise<void> => {
		const mine = ++latest;
		charts.classList.add("loading");
		try {
			const u = await call(`usage?hours=${hours}`);
			if (mine !== latest) return; // another range was picked meanwhile
			if (!isUsage(u)) throw new Error("The hub sent something else than the usage.");
			data = u;
			draw();
		} finally {
			if (mine === latest) charts.classList.remove("loading");
		}
	};
	byId("usage").replaceChildren(el("h2", "", "Usage"),
		el("div", "row",
			choice("Time", ranges, (r) => `Last ${r.label}`, () => ranges.find((r) => r.hours === hours) ?? ranges[0], (r) => {
				hours = r?.hours ?? 24;
				load().catch(fail);
			}),
			choice("What to show", metrics, (m) => m.label, () => metric, (m) => {
				metric = m;
				draw();
			})),
		charts, tip);
	let width = 0;
	new ResizeObserver(() => {
		if (charts.clientWidth !== width) {
			width = charts.clientWidth;
			draw();
		}
	}).observe(charts);
	const loop = async (): Promise<void> => {
		// Not under the pointer or the keyboard of someone who reads it
		if (!document.hidden && tip.hidden) await load().catch(fail);
		setTimeout(() => void loop(), 60_000);
	};
	void loop();
}
