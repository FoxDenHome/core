// How busy machines were, and how much of what they requested claims used: small graphs of the
// last hour, and dialogs with the charts.

import { call, el, svg, when } from "./dom";
import { dialog } from "./page";

interface Efficiency {
	cpu_percent: number | null;
	memory_percent: number | null;
	threads: number | null;
	memory_gb: number | null;
	memory_peak_gb: number;
}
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
	efficiency?: Efficiency; // left out if nothing was measured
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
interface ClaimUsage {
	claim: UsageClaim;
	from: string;
	to: string;
	step_s: number;
	threads: Series;
	memory_gb: Series;
	cpu_percent: Series;
	memory_percent: Series;
}

function isUsage(v: unknown): v is Usage {
	return typeof v === "object" && v !== null && "nodes" in v && Array.isArray(v.nodes) && "claims" in v && Array.isArray(v.claims);
}

function isClaimUsage(v: unknown): v is ClaimUsage {
	return typeof v === "object" && v !== null && "claim" in v && "cpu_percent" in v && Array.isArray(v.cpu_percent) && "memory_percent" in v && Array.isArray(v.memory_percent);
}

async function getUsage(hours: number): Promise<Usage> {
	const u = await call(`usage?hours=${hours}`);
	if (!isUsage(u)) throw new Error("The hub sent something else than the usage.");
	return u;
}

export type Kind = "cpu" | "memory" | "gpu";

interface Metric {
	kind: Kind; // and class of its marks
	label: string;
	unit: string;
	total: (n: NodeUsage) => number;
	used: (n: NodeUsage) => Series;
	peak?: (n: NodeUsage) => Series;
	// What a claim requested of it; left out if claims don't say
	requested?: (c: UsageClaim) => number;
}

const threadsOf = (percent: Series, n: NodeUsage): Series => percent.map((v) => (v === null ? null : (v / 100) * n.threads));
const metrics: Metric[] = [
	{
		kind: "cpu", label: "CPU", unit: "threads",
		total: (n) => n.threads,
		used: (n) => threadsOf(n.cpu, n),
		peak: (n) => threadsOf(n.cpu_peak, n),
		requested: (c) => c.threads,
	},
	{ kind: "memory", label: "Memory", unit: "GB", total: (n) => n.total_gb, used: (n) => n.memory_gb, requested: (c) => c.memory_gb },
	{ kind: "gpu", label: "GPU", unit: "% busy", total: () => 100, used: (n) => n.gpu ?? [] },
];

export function amount(v: number): string {
	return v >= 10 ? v.toFixed(0) : String(Number(v.toFixed(1)));
}

function orDash(v: number | null): string {
	return v === null ? "–" : amount(v);
}

function percent(v: number | null): string {
	return v === null ? "–" : `${v.toFixed(0)}%`;
}

function average(s: Series): number | null {
	const known = s.filter((v) => v !== null);
	return known.length === 0 ? null : known.reduce((a, b) => a + b, 0) / known.length;
}

function highest(s: Series): number | null {
	return s.reduce((a, b) => (a === null ? b : b === null ? a : Math.max(a, b)), null);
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

function lasted(b: Bar): string {
	return `${duration(b.end - b.start)}${b.claim.end === undefined ? " so far" : ""}`;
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

// Icons

// Eight teeth around a hole
function cogPath(): string {
	const points: string[] = [];
	for (let tooth = 0; tooth < 8; tooth++) {
		for (const [turn, radius] of [[-0.3, 7.2], [-0.17, 10], [0.17, 10], [0.3, 7.2]] as const) {
			const angle = ((tooth + turn) / 8) * 2 * Math.PI;
			points.push(`${(12 + radius * Math.sin(angle)).toFixed(2)},${(12 - radius * Math.cos(angle)).toFixed(2)}`);
		}
	}
	return `M${points.join("L")}ZM15.2,12a3.2,3.2 0 1 0 -6.4,0a3.2,3.2 0 1 0 6.4,0Z`;
}

const icons = {
	chart: "M4 4V20H20M8 15L12 10L15 13L20 6",
	cog: cogPath(),
	back: "M14 6L8 12L14 18",
	close: "M6 6L18 18M18 6L6 18",
};

export function iconButton(icon: keyof typeof icons, label: string, act: () => void): HTMLButtonElement {
	const b = document.createElement("button");
	b.className = "icon";
	b.title = label;
	b.setAttribute("aria-label", label);
	b.append(svg("svg", { viewBox: "0 0 24 24", "aria-hidden": "true" }, svg("path", { d: icons[icon] })));
	b.addEventListener("click", act);
	return b;
}

// Tooltips

interface Row {
	key: string; // class of its mark, "" for none
	value: string;
	label: string;
}

const tip = el("div", "tip");
tip.hidden = true;

function showTip(on: Element, x: number, y: number, title: string, rows: Row[], more = ""): void {
	tip.replaceChildren(el("div", "dim", title),
		...rows.map((r) => el("div", "tip-row", el("span", `key ${r.key}`), el("strong", "", r.value), el("span", "dim", r.label))),
		...(more === "" ? [] : [el("div", "dim", more)]));
	// Nothing outside of an open dialog is above it
	const home = on.closest("dialog") ?? on.closest("section") ?? document.body;
	if (tip.parentElement !== home) home.append(tip);
	tip.hidden = false;
	const box = tip.getBoundingClientRect();
	const width = document.documentElement.clientWidth;
	tip.style.left = `${Math.max(8, x + 14 + box.width > width - 8 ? x - 14 - box.width : x + 14)}px`;
	tip.style.top = `${Math.max(8, Math.min(y + 14, window.innerHeight - box.height - 8))}px`;
}

// Whether someone reads a tooltip in there
export function reading(id: string): boolean {
	return !tip.hidden && tip.parentElement?.id === id;
}

// Charts

interface Line {
	key: string; // class of its marks
	values: Series; // one for every step
	area?: boolean;
}
interface Panel {
	title: string;
	total: number;
	lines: Line[];
	// What was requested, from when until when
	requested?: { from: number; to: number; value: number }[];
}
interface Chart {
	label: string;
	from: number;
	to: number;
	step: number; // ms
	panels: Panel[];
	bars: Bar[];
	rows: (i: number, start: number, end: number) => Row[];
}

// Where the number of a step goes: its middle, but the last one isn't over yet
function middle(c: { from: number; to: number; step: number }, i: number): number {
	return Math.min(c.from + (i + 0.5) * c.step, c.to);
}

// The parts of a series between its gaps, as a machine can be off in between
function parts(values: Series, x: (i: number) => number, y: (v: number) => number): [number, number][][] {
	const out: [number, number][][] = [];
	let part: [number, number][] | null = null;
	values.forEach((v, i) => {
		if (v === null) {
			part = null;
			return;
		}
		if (part === null) out.push((part = []));
		part.push([x(i), y(v)]);
	});
	// A single point would be a line without a length
	return out.map((p) => (p.length === 1 ? p.flatMap(([px, py]): [number, number][] => [[px, py], [px + 1, py]]) : p));
}

function drawLine(line: Line, x: (i: number) => number, y: (v: number) => number, bottom: number): SVGElement[] {
	return parts(line.values, x, y).flatMap((points) => {
		const d = points.map(([px, py]) => `${px.toFixed(1)},${py.toFixed(1)}`).join("L");
		const area = svg("path", { class: `area ${line.key}`, d: `M${points[0]?.[0].toFixed(1) ?? 0},${bottom}L${d}L${points.at(-1)?.[0].toFixed(1) ?? 0},${bottom}Z` });
		return [...(line.area === true ? [area] : []), svg("path", { class: `line ${line.key}`, d: `M${d}` })];
	});
}

function drawRequested(spans: { from: number; to: number; value: number }[], x: (t: number) => number, y: (v: number) => number): SVGElement {
	const d = spans.map((s) => `${x(s.from).toFixed(1)},${y(s.value).toFixed(1)}L${x(s.to).toFixed(1)},${y(s.value).toFixed(1)}`).join("L");
	return svg("path", { class: "line requested", d: `M${d}` });
}

// Changes only where a claim starts or ends. Where a step is long, it is averaged over that
// instead, as what is used is
function requestedSpans(bars: Bar[], of: (c: UsageClaim) => number, u: { from: number; to: number; step: number }): { from: number; to: number; value: number }[] {
	const changes: number[] = [];
	if (u.step <= 240_000) changes.push(...bars.flatMap((b) => [b.start, b.end]));
	else for (let t = u.from; t < u.to; t += u.step) changes.push(t);
	const edges = [...new Set([u.from, u.to, ...changes])].filter((t) => t >= u.from && t <= u.to).sort((a, b) => a - b);
	return edges.slice(0, -1).map((from, i) => {
		const to = edges[i + 1] ?? u.to;
		return { from, to, value: requestedBetween(bars, of, from, to) };
	});
}

// Round times for the axis, in the browser's time zone
function ticks(from: number, to: number, most: number): { at: number; label: string }[] {
	const minute = 60_000;
	const step = [5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 7200, 14400].find((m) => (to - from) / (m * minute) <= most) ?? 14400;
	const at = new Date(from);
	at.setHours(0, 0, 0, 0);
	const out: { at: number; label: string }[] = [];
	while (at.getTime() <= to) {
		if (at.getTime() >= from) {
			const midnight = at.getHours() === 0 && at.getMinutes() === 0;
			out.push({ at: at.getTime(), label: midnight ? at.toLocaleDateString([], { month: "short", day: "numeric" }) : at.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) });
		}
		// Not by adding milliseconds, for the days when clocks change
		at.setMinutes(at.getMinutes() + step);
	}
	return out;
}

const left = 34;
const right = 10;
const heading = 34;
const plot = 84;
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

function claimRequest(c: UsageClaim): string {
	return `${c.threads} threads, ${amount(c.memory_gb)} GB${c.gpu === true ? ", GPU" : ""}${c.local === true ? ", outside of foxcompute" : ""}`;
}

// Panels below each other, and the claims below them, all on one time axis
function draw(c: Chart, width: number): SVGElement {
	const { from, to, step } = c;
	const rows = lanes(c.bars);
	const inner = width - left - right;
	const lanesTop = c.panels.length * (heading + plot) + (rows.length > 0 ? heading : 6);
	const axisTop = lanesTop + rows.length * lane;
	const height = axisTop + axis;
	const count = Math.max(1, ...c.panels.flatMap((p) => p.lines.map((l) => l.values.length)));
	const x = (t: number): number => left + ((Math.min(Math.max(t, from), to) - from) / Math.max(1, to - from)) * inner;

	const s = svg("svg", { class: "chart", width, height, viewBox: `0 0 ${width} ${height}`, tabindex: 0, role: "img", "aria-label": `${c.label}. The arrow keys move through it, and the numbers are below.` });
	for (const t of ticks(from, to, Math.max(2, Math.floor(inner / 80)))) {
		const at = x(t.at);
		const half = textWidth(t.label) / 2;
		s.append(svg("line", { class: "gridline", x1: at, x2: at, y1: heading, y2: axisTop }));
		if (at - half >= 0 && at + half <= width) s.append(svg("text", { x: at, y: axisTop + 18, "text-anchor": "middle" }, t.label));
	}
	c.panels.forEach((p, i) => {
		const top = i * (heading + plot) + heading;
		const bottom = top + plot;
		const y = (v: number): number => bottom - (Math.min(v, p.total) / p.total) * plot;
		s.append(svg("text", { class: "title", x: 0, y: top - 9 }, p.title));
		for (const v of [0, p.total / 2, p.total]) {
			s.append(svg("line", { class: v === 0 ? "base" : "gridline", x1: left, x2: width - right, y1: y(v), y2: y(v) }),
				svg("text", { x: left - 6, y: y(v) + 4, "text-anchor": "end" }, amount(v)));
		}
		for (const line of p.lines) s.append(...drawLine(line, (step) => x(middle(c, step)), y, bottom));
		if (p.requested !== undefined && p.requested.length > 0) s.append(drawRequested(p.requested, x, y));
	});

	const marks = new Map<EventTarget, Bar>();
	if (rows.length > 0) s.append(svg("text", { class: "title", x: 0, y: lanesTop - 9 }, "Claims"));
	rows.forEach((row, i) => {
		for (const b of row) {
			const at = x(b.start);
			const w = Math.max(3, x(b.end) - at - 2); // 2 between neighbors
			const mark = svg("rect", { class: "claim", x: at, y: lanesTop + i * lane + 2, width: w, height: lane - 4, rx: Math.min(4, w / 2) });
			mark.addEventListener("click", () => {
				openClaimStats(b.claim.id, b.claim.node);
			});
			marks.set(mark, b);
			s.append(mark);
			if (textWidth(b.claim.agent) + 12 <= w) s.append(svg("text", { class: "claim-name", x: at + 6, y: lanesTop + i * lane + 14 }, b.claim.agent));
		}
	});

	const cross = svg("line", { class: "cross", y1: heading, y2: axisTop, visibility: "hidden" });
	s.append(cross);
	let at = count - 1;
	const readout = (px: number, py: number): void => {
		const t = middle(c, at);
		const start = from + at * step;
		const end = Math.min(start + step, to);
		cross.setAttribute("x1", String(x(t)));
		cross.setAttribute("x2", String(x(t)));
		cross.setAttribute("visibility", "visible");
		const on = c.bars.filter((b) => b.start < end && b.end > start);
		showTip(s, px, py, when(new Date(t).toISOString()),
			[...c.rows(at, start, end), ...on.slice(0, 6).map((b) => ({ key: "", value: b.claim.agent, label: claimRequest(b.claim) }))],
			on.length > 6 ? `and ${on.length - 6} more` : "");
	};
	const hide = (): void => {
		tip.hidden = true;
		cross.setAttribute("visibility", "hidden");
	};
	s.addEventListener("pointermove", (e) => {
		const bar = e.target === null ? undefined : marks.get(e.target);
		if (bar !== undefined) {
			const { claim } = bar;
			cross.setAttribute("visibility", "hidden");
			showTip(s, e.clientX, e.clientY, `${when(claim.start)}, ${lasted(bar)}`,
				[{ key: "requested", value: claim.agent, label: claimRequest(claim) }, ...efficiencyRows(claim.efficiency)], claim.purpose);
			return;
		}
		const box = s.getBoundingClientRect();
		// The page shrinks the chart where it doesn't fit
		const t = from + (((e.clientX - box.left) * (width / box.width) - left) / inner) * (to - from);
		at = Math.max(0, Math.min(count - 1, Math.floor((t - from) / step)));
		readout(e.clientX, e.clientY);
	});
	s.addEventListener("pointerleave", hide);
	s.addEventListener("blur", hide);
	const byKey = (): void => {
		const box = s.getBoundingClientRect();
		readout(box.left + x(middle(c, at)) * (box.width / width), box.top + heading);
	};
	s.addEventListener("focus", () => {
		if (s.matches(":focus-visible")) byKey();
	});
	s.addEventListener("keydown", (e) => {
		if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
		e.preventDefault();
		at = Math.max(0, Math.min(count - 1, at + (e.key === "ArrowLeft" ? -1 : 1)));
		byKey();
	});
	return s;
}

// The last hour, for the machines' cards

let recent: Usage | null = null;

export function spark(node: string, kind: Kind): SVGElement | null {
	const u = recent;
	const n = u?.nodes.find((x) => x.name === node);
	const metric = metrics.find((m) => m.kind === kind);
	if (u === null || n === undefined || metric === undefined) return null;
	const used = metric.used(n);
	if (used.every((v) => v === null)) return null;
	const c = { from: Date.parse(u.from), to: Date.parse(u.to), step: u.step_s * 1000 };
	const total = metric.total(n);
	const width = 120;
	const height = 36;
	const x = (t: number): number => ((Math.min(Math.max(t, c.from), c.to) - c.from) / (c.to - c.from)) * width;
	const y = (v: number): number => height - 1 - (Math.min(v, total) / total) * (height - 2);
	const bars = barsOf(u, node);
	const { requested } = metric;
	const s = svg("svg", { class: "spark", viewBox: `0 0 ${width} ${height}`, preserveAspectRatio: "none", role: "img", "aria-label": `${metric.label} in the last hour: ${orDash(average(used))} of ${amount(total)} ${metric.unit} on average` });
	s.append(...drawLine({ key: kind, values: used, area: true }, (i) => x(middle(c, i)), y, height));
	if (requested !== undefined && bars.length > 0) s.append(drawRequested(requestedSpans(bars, requested, c), x, y));
	const cross = svg("line", { class: "cross", y1: 0, y2: height, visibility: "hidden" });
	s.append(cross);
	s.addEventListener("pointermove", (e) => {
		const box = s.getBoundingClientRect();
		const t = c.from + ((e.clientX - box.left) / box.width) * (c.to - c.from);
		const i = Math.max(0, Math.min(used.length - 1, Math.floor((t - c.from) / c.step)));
		const at = x(middle(c, i));
		cross.setAttribute("x1", String(at));
		cross.setAttribute("x2", String(at));
		cross.setAttribute("visibility", "visible");
		const start = c.from + i * c.step;
		showTip(s, e.clientX, e.clientY, when(new Date(middle(c, i)).toISOString()), metricRows(metric, n, bars, i, start, Math.min(start + c.step, c.to)));
	});
	s.addEventListener("pointerleave", () => {
		tip.hidden = true;
		cross.setAttribute("visibility", "hidden");
	});
	return s;
}

function metricRows(m: Metric, n: NodeUsage, bars: Bar[], i: number, start: number, end: number): Row[] {
	const v = m.used(n)[i] ?? null;
	const top = m.peak?.(n)[i] ?? null;
	return [
		{ key: m.kind, value: v === null ? "Off" : amount(v), label: v === null ? m.label : `${m.kind === "gpu" ? "% GPU busy" : `${m.unit} of ${amount(m.total(n))} used`}${top === null ? "" : `, ${amount(top)} at most`}` },
		...(m.requested === undefined || bars.length === 0 ? [] : [{ key: "requested", value: amount(requestedBetween(bars, m.requested, start, end)), label: `${m.unit} requested` }]),
	];
}

// Efficiency

function efficiencyRows(e: Efficiency | undefined): Row[] {
	return e === undefined ? [] : [
		{ key: "cpu", value: percent(e.cpu_percent), label: "of the requested CPU used" },
		{ key: "memory", value: percent(e.memory_percent), label: "of the requested memory used" },
	];
}

function meter(kind: Kind, label: string, value: number | null): HTMLElement {
	const fill = el("span", `fill ${kind}`);
	fill.style.width = `${value ?? 0}%`;
	return el("span", "meter", label === "" ? null : el("span", "dim", label), el("span", "track", fill), el("span", "number", percent(value)));
}

// Of a claim on a machine's card, null as long as nothing was measured
export function efficiencyMeters(id: string): HTMLElement | null {
	const e = recent?.claims.find((c) => c.id === id)?.efficiency;
	if (e === undefined) return null;
	const box = el("div", "meters small", meter("cpu", "CPU", e.cpu_percent), meter("memory", "Memory", e.memory_percent));
	box.title = "How much of what it requested it used so far, on average";
	return box;
}

// The efficiency of several claims: those that requested more, or for longer, count for more
function overall(bars: Bar[], of: (e: Efficiency) => number | null, size: (c: UsageClaim) => number): number | null {
	let sum = 0;
	let weight = 0;
	for (const b of bars) {
		const v = b.claim.efficiency === undefined ? null : of(b.claim.efficiency);
		if (v === null) continue;
		const w = size(b.claim) * Math.max(1, b.end - b.start);
		sum += v * w;
		weight += w;
	}
	return weight === 0 ? null : sum / weight;
}

// Dialogs

function table(head: string[], rows: (string | Node)[][]): HTMLElement {
	return el("div", "scroll", el("table", "",
		el("thead", "", el("tr", "", ...head.map((h) => el("th", "", h)))),
		el("tbody", "", ...rows.map((r) => el("tr", "", ...r.map((c) => el("td", "", c)))))));
}

function choice<T>(label: string, all: T[], name: (t: T) => string, current: T | undefined, pick: (t: T) => void): HTMLElement {
	const buttons = all.map((t) => {
		const b = document.createElement("button");
		b.textContent = name(t);
		b.className = "small";
		b.setAttribute("aria-pressed", String(t === current));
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

const ranges = [
	{ hours: 1, label: "Hour" },
	{ hours: 6, label: "6 hours" },
	{ hours: 24, label: "24 hours" },
	{ hours: 168, label: "7 days" },
	{ hours: 720, label: "30 days" },
];
let hours = 24;

// What the dialog shows: drawn for a width, once load is done
let load: (() => Promise<void>) | null = null;
let drawBody: ((width: number) => Element[]) | null = null;
const body = el("div", "stats-body");
let latest = 0;
let shownWidth = 0;

function redraw(): void {
	if (drawBody === null) return;
	tip.hidden = true;
	shownWidth = body.clientWidth;
	body.replaceChildren(...drawBody(Math.max(260, shownWidth)));
}

function reload(): void {
	const mine = ++latest;
	body.classList.add("loading");
	load?.()
		.then(() => {
			if (mine === latest) redraw();
		})
		.catch((err: unknown) => {
			if (mine === latest) body.replaceChildren(el("p", "warn", err instanceof Error ? err.message : String(err)));
		})
		.finally(() => {
			if (mine === latest) body.classList.remove("loading");
		});
}

function openStats(title: string, controls: HTMLElement | null, back: HTMLElement | null, start: (fresh: () => boolean) => Promise<(width: number) => Element[]>): void {
	const box = dialog("stats");
	drawBody = null;
	load = async (): Promise<void> => {
		const mine = latest;
		const draw = await start(() => mine === latest);
		if (mine === latest) drawBody = draw;
	};
	body.replaceChildren(el("p", "dim", "Loading…"));
	const close = iconButton("close", "Close", () => {
		box.close();
	});
	box.replaceChildren(el("div", "head", el("div", "stats-title", back, el("h3", "", title)), controls, close), body);
	if (!box.open) box.showModal();
	box.scrollTop = 0;
	reload();
}

export function openMachineStats(name: string): void {
	openStats(name, choice("Time", ranges, (r) => r.label, ranges.find((r) => r.hours === hours), (r) => {
		hours = r.hours;
		reload();
	}), null, async () => {
		const u = await getUsage(hours);
		return (width) => machineBody(u, name, width);
	});
}

function machineBody(u: Usage, name: string, width: number): Element[] {
	const n = u.nodes.find((x) => x.name === name);
	const bars = barsOf(u, name);
	if (n === undefined) return [el("p", "dim", "Nothing was recorded in this time.")];
	const shown = metrics.filter((m) => m.used(n).some((v) => v !== null));
	const c = { from: Date.parse(u.from), to: Date.parse(u.to), step: u.step_s * 1000 };
	const chart = draw({
		...c,
		label: `How busy ${name} was, and its claims`,
		bars,
		panels: shown.map((m) => ({
			title: `${m.label}, ${m.unit}`,
			total: m.total(n),
			lines: [{ key: m.kind, values: m.used(n), area: true }],
			...(m.requested === undefined || bars.length === 0 ? {} : { requested: requestedSpans(bars, m.requested, c) }),
		})),
		rows: (i, start, end) => shown.flatMap((m) => metricRows(m, n, bars, i, start, end)),
	}, width);
	const legend = el("div", "legend small dim",
		el("span", "", el("span", "key cpu"), el("span", "key memory"), el("span", "key gpu"), "Used by everything on the machine"),
		el("span", "", el("span", "key requested"), "Requested by claims"));
	const numbers = table(["", "Has", "Used on average", "At most", "Requested on average"], shown.map((m) => [
		`${m.label}, ${m.unit}`, amount(m.total(n)), orDash(average(m.used(n))), orDash(highest((m.peak ?? m.used)(n))),
		m.requested === undefined ? "–" : amount(requestedBetween(bars, m.requested, c.from, c.to)),
	]));
	return [legend, chart, numbers, ...claimsTable(bars)];
}

function claimsTable(bars: Bar[]): HTMLElement[] {
	if (bars.length === 0) return [];
	const cpu = overall(bars, (e) => e.cpu_percent, (c) => c.threads);
	const memory = overall(bars, (e) => e.memory_percent, (c) => c.memory_gb);
	return [
		el("h4", "", "Claims and their efficiency"),
		el("p", "small dim", cpu === null && memory === null
			? "How much of what they requested claims used. Nothing was measured for these."
			: `Together they used ${percent(cpu)} of the CPU and ${percent(memory)} of the memory they requested.`),
		table(["Claim", "Requested", "Started", "CPU used", "Memory used", ""], [...bars].reverse().map((b) => {
			const e = b.claim.efficiency;
			return [
				el("div", "", el("strong", "", b.claim.agent), el("div", "dim", b.claim.purpose)),
				claimRequest(b.claim),
				el("div", "", when(b.claim.start), el("div", "dim", lasted(b))),
				e === undefined ? "–" : meter("cpu", "", e.cpu_percent),
				e === undefined ? "–" : meter("memory", "", e.memory_percent),
				iconButton("chart", `Usage of ${b.claim.agent}`, () => {
					openClaimStats(b.claim.id, b.claim.node);
				}),
			];
		})),
	];
}

// from is the machine whose dialog leads there
export function openClaimStats(id: string, from?: string): void {
	const back = from === undefined ? null : iconButton("back", `Back to ${from}`, () => {
		openMachineStats(from);
	});
	const title = recent?.claims.find((c) => c.id === id)?.agent ?? "Claim";
	openStats(title, null, back, async (fresh) => {
		const u = await call(`claims/${encodeURIComponent(id)}/usage`);
		if (!isClaimUsage(u)) throw new Error("The hub sent something else than the usage of a claim.");
		const heading = dialog("stats").querySelector("h3");
		if (heading !== null && fresh()) heading.textContent = u.claim.agent;
		return (width) => claimBody(u, width);
	});
}

function tile(kind: Kind, label: string, value: number | null, about: string): HTMLElement {
	return el("div", "tile", el("div", "small dim", el("span", `key ${kind}`), label), el("div", "big", percent(value)), el("div", "small dim", about));
}

function claimBody(u: ClaimUsage, width: number): Element[] {
	const c = u.claim;
	const from = Date.parse(u.from);
	const to = Date.parse(u.to);
	const about = [
		el("p", "", c.purpose),
		el("p", "small dim", `${claimRequest(c)} on ${c.node} · from ${when(c.start)}, ${lasted({ claim: c, start: Date.parse(c.start), end: to })} · ${c.token}`),
	];
	const e = c.efficiency;
	if (e === undefined) {
		return [...about, el("p", "", c.local === true
			? "It was only announced and runs outside of foxcompute, so what it uses isn't measured."
			: "Nothing was measured yet, or it is from before the hub did that.")];
	}
	const requested = (value: number): { from: number; to: number; value: number }[] => [{ from: Math.max(from, Date.parse(c.start)), to, value }];
	const chart = draw({
		label: `How much of what it requested ${c.agent} used`,
		from, to, step: u.step_s * 1000, bars: [],
		panels: [
			{ title: "Efficiency, % of the request used", total: 100, lines: [{ key: "cpu", values: u.cpu_percent }, { key: "memory", values: u.memory_percent }] },
			{ title: "CPU, threads", total: Math.max(c.threads, highest(u.threads) ?? 0), lines: [{ key: "cpu", values: u.threads, area: true }], requested: requested(c.threads) },
			{ title: "Memory, GB", total: Math.max(c.memory_gb, highest(u.memory_gb) ?? 0), lines: [{ key: "memory", values: u.memory_gb, area: true }], requested: requested(c.memory_gb) },
		],
		rows: (i) => [
			{ key: "cpu", value: percent(u.cpu_percent[i] ?? null), label: `of the requested CPU: ${orDash(u.threads[i] ?? null)} of ${c.threads} threads` },
			{ key: "memory", value: percent(u.memory_percent[i] ?? null), label: `of the requested memory: ${orDash(u.memory_gb[i] ?? null)} of ${amount(c.memory_gb)} GB` },
		],
	}, width);
	return [
		...about,
		el("div", "tiles",
			tile("cpu", "CPU efficiency", e.cpu_percent, `${orDash(e.threads)} of ${c.threads} threads on average`),
			tile("memory", "Memory efficiency", e.memory_percent, `${orDash(e.memory_gb)} of ${amount(c.memory_gb)} GB on average, ${amount(e.memory_peak_gb)} at most`)),
		el("div", "legend small dim",
			el("span", "", el("span", "key cpu"), "CPU"),
			el("span", "", el("span", "key memory"), "Memory"),
			el("span", "", el("span", "key requested"), "Requested")),
		chart,
		el("p", "small dim", "What it used beyond its request doesn't raise the efficiency. Nix builds run in the machine's Nix daemon, so they aren't counted."),
	];
}

export function startRecent(fail: (err: unknown) => void): void {
	new ResizeObserver(() => {
		if (body.clientWidth !== shownWidth && body.clientWidth > 0) redraw();
	}).observe(body);
	let turn = 0;
	const loop = async (): Promise<void> => {
		if (!document.hidden) {
			await getUsage(1).then((u) => {
				recent = u;
			}).catch(fail);
			// Not under the pointer or the keyboard of someone who reads it
			if (++turn % 2 === 0 && dialog("stats").open && !reading("stats")) reload();
		}
		setTimeout(() => void loop(), 30_000);
	};
	void loop();
}
