// The machines: a card for each, and the dialog that changes how it is used.

import { call, el, when, type Child } from "./dom";
import { button, edit, onClick } from "./page";
import { amount, efficiencyMeters, iconButton, openClaimStats, openMachineStats, spark } from "./usage";

interface Room {
	threads: number;
	memory_gb: number;
}
interface Want {
	threads: number;
	memory_gb: number;
	limit_threads?: number;
	limit_memory_gb?: number;
	gpu?: boolean;
	untrusted?: boolean;
	exclusive?: boolean;
	node?: string;
}
export interface Claim {
	id: string;
	token: string;
	agent: string;
	purpose: string;
	want: Want;
	local?: boolean; // only announced
	expires: string;
}
interface Hours {
	from: string;
	to: string;
	days?: number[];
}
interface Quiet {
	zone?: string;
	hours?: Hours[];
}
export interface Machine {
	name: string;
	online: boolean;
	last_seen: string;
	description?: string;
	claimable: boolean;
	closed?: string;
	warning?: string;
	closes_at?: string;
	quiet_hours?: Quiet;
	free: Room;
	reserve: Room;
	priority: number;
	untrusted: boolean;
	can_untrusted: boolean;
	cpu: { model: string; generation?: string; year?: number; cores: number; threads: number; sockets: number; emulated_archs?: string[] };
	memory: { total_gb: number; available_gb: number; type?: string; speed_mts?: number };
	gpus?: { name: string; vram_gb?: number; vram_used_gb?: number; busy_percent?: number }[];
	disks?: { path: string; fs: string; free_gb: number; total_gb: number }[];
	system: { os: string; on_battery?: boolean };
	load: { cpu_percent: number };
	top_units?: { name: string; cores_used: number; memory_gb: number }[];
	claims?: Claim[];
	rental?: string;
}
function claimText(c: Claim): string {
	const w = c.want;
	const upTo = (limit: number | undefined, request: number): string => (limit === undefined || limit <= request ? "" : ` (up to ${Number(limit.toFixed(1))})`);
	return `${w.threads}${upTo(w.limit_threads, w.threads)} threads · ${w.memory_gb}${upTo(w.limit_memory_gb, w.memory_gb)} GB`;
}

export function claimItem(c: Claim, until: string): HTMLElement {
	const w = c.want;
	const tags = [
		w.gpu === true ? "GPU" : "",
		w.exclusive === true ? "exclusive" : "",
		w.untrusted === true ? "untrusted" : "",
		c.local === true ? "outside of foxcompute" : "",
	].filter((t) => t !== "");
	const stats = until === "until" ? iconButton("chart", `Usage of ${c.agent}`, () => {
		openClaimStats(c.id);
	}) : null;
	if (stats !== null) stats.id = `stats-${c.id}`;
	return el("li", "claim-item",
		el("div", "head", el("strong", "", c.agent),
			el("span", "tools", stats, button("End", "small", () => call(`claims/${c.id}/release`, {}), c.local === true
				? `Forget what ${c.agent} announced? Its work isn't stopped, but others can claim its part of the machine.`
				: `End the claim of ${c.agent}? This kills what it runs and deletes its files.`))),
		el("div", "small", c.purpose),
		el("div", "small tags", claimText(c), ...tags.map((t) => el("span", "tag", t))),
		until === "until" && c.local !== true ? efficiencyMeters(c.id) : null,
		el("div", "dim small", `${until} ${when(c.expires)} · ${c.token}`));
}

const weekdays = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function quietText(q: Quiet): string {
	return (q.hours ?? []).map((h) => `${h.from} to ${h.to}${h.days === undefined ? "" : ` (${h.days.map((d) => weekdays[d] ?? "?").join(", ")})`}`).join("; ");
}

// As last seen, since a dialog can stay open while others change things
const latest = new Map<string, Machine>();

function path(m: Machine, what: string): string {
	return `nodes/${encodeURIComponent(m.name)}/${what}`;
}

function input(type: string, value: string, label = ""): HTMLInputElement {
	const i = document.createElement("input");
	i.type = type;
	i.value = value;
	if (label !== "") i.setAttribute("aria-label", label);
	return i;
}

function numberInput(value: number, least: number, most: number, step: string): HTMLInputElement {
	const i = input("number", String(value));
	i.min = String(least);
	i.max = String(most);
	i.step = step;
	return i;
}

function readNumber(i: HTMLInputElement, what: string): number {
	if (i.value === "" || !i.checkValidity()) throw new Error(`${what}: ${i.validationMessage === "" ? "enter a number" : i.validationMessage}`);
	return i.valueAsNumber;
}

function setting(title: string, about: string, ...content: Child[]): HTMLElement {
	return el("fieldset", "", el("legend", "", title), el("p", "small dim", about), ...content);
}

function quietEditor(old: Hours[]): { box: HTMLElement; read: () => Hours[] } {
	const rows = el("div", "");
	const all: (() => Hours | null)[] = [];
	const add = (h: Hours): void => {
		const from = input("time", h.from, "From");
		const to = input("time", h.to, "To");
		const boxes = weekdays.map((_, d) => {
			const i = input("checkbox", "");
			i.checked = h.days === undefined || h.days.includes(d);
			return i;
		});
		const remove = document.createElement("button");
		remove.textContent = "Remove";
		remove.className = "small";
		const row = el("div", "hours",
			el("div", "row", from, "to", to, remove),
			el("div", "row small", ...weekdays.map((name, d) => el("label", "", boxes[d] ?? null, ` ${name}`))));
		remove.addEventListener("click", () => {
			row.remove();
		});
		rows.append(row);
		all.push(() => {
			if (!row.isConnected) return null;
			const days = weekdays.map((_, d) => d).filter((d) => boxes[d]?.checked === true);
			if (days.length === 0) throw new Error("Quiet hours: pick at least one day, or remove them.");
			return days.length === 7 ? { from: from.value, to: to.value } : { from: from.value, to: to.value, days };
		});
	};
	old.forEach(add);
	const more = document.createElement("button");
	more.textContent = "Add hours";
	more.className = "small";
	more.addEventListener("click", () => {
		add({ from: "22:00", to: "08:00" });
	});
	return { box: el("div", "", rows, el("div", "row", more)), read: () => all.map((f) => f()).filter((h) => h !== null) };
}

function editMachine(m: Machine): void {
	const description = document.createElement("textarea");
	description.value = m.description ?? "";
	description.rows = 3;
	description.maxLength = 1000;
	description.setAttribute("aria-label", "Description");
	const threads = numberInput(m.reserve.threads, 0, m.cpu.threads, "1");
	const memory = numberInput(m.reserve.memory_gb, 0, m.memory.total_gb, "any");
	const priority = numberInput(m.priority, 0.01, 100, "any");
	priority.setAttribute("aria-label", "Priority");
	const untrusted = input("checkbox", "");
	untrusted.checked = m.untrusted;
	const zone = m.quiet_hours?.zone ?? Intl.DateTimeFormat().resolvedOptions().timeZone;
	const quiet = quietEditor(m.quiet_hours?.hours ?? []);
	const before = JSON.stringify(m.quiet_hours?.hours ?? []);
	const claims = (m.claims ?? []).length;

	// Only what was changed, and nothing before all of it was read
	const store = async (): Promise<void> => {
		const reserve = { threads: readNumber(threads, "Threads"), memory_gb: readNumber(memory, "Memory") };
		const eager = readNumber(priority, "Priority");
		const hours = quiet.read();
		if (description.value !== (m.description ?? "")) await call(path(m, "description"), { description: description.value });
		if (reserve.threads !== m.reserve.threads || reserve.memory_gb !== m.reserve.memory_gb) await call(path(m, "reserve"), { reserve });
		if (eager !== m.priority) await call(path(m, "priority"), { priority: eager });
		if (untrusted.checked !== m.untrusted) await call(path(m, "untrusted"), { untrusted: untrusted.checked });
		if (JSON.stringify(hours) !== before) await call(path(m, "settings"), { enabled: (latest.get(m.name) ?? m).claimable, quiet: { zone, hours } });
	};
	edit(m.name, [
		setting("Description", "What it is good for. All agents get to read it.", description),
		setting("Kept for itself", "Claims can't request this. Count in what its own services use. Claims that are on it already keep what they requested.",
			el("div", "row",
				el("label", "", threads, ` of ${m.cpu.threads} threads`),
				el("label", "", memory, ` of ${m.memory.total_gb} GB of memory`))),
		setting("Priority", "How eagerly the hub picks it over others that fit, too: 1 is normal, less is for machines to spare.", priority),
		setting("Quiet hours", `It takes no new claims then, and those made before have to fit in before. Claims that are on it already go on. Days are those the hours start on. Times are in ${zone}.`, quiet.box),
		...(m.can_untrusted ? [setting("Untrusted code", "Such claims are kept off private addresses and its own, but reach every public one, also those of services on it.",
			el("label", "", untrusted, " Take claims for untrusted code"))] : []),
	], store, m.rental !== undefined ? undefined : {
		label: "Delete machine",
		confirm: `Delete ${m.name}?${claims > 0 ? ` This ends the ${claims} claim(s) on it.` : ""} To add it again, it needs a new token, unless it uses the one our machines share.`,
		act: () => call(path(m, "delete"), {}),
	});
}

// Whether it takes claims, as a switch
function claimSwitch(m: Machine): HTMLElement | null {
	if (!m.claimable && m.closed !== undefined && m.closed !== "disabled") return null; // it can't
	const claims = (m.claims ?? []).length;
	const b = document.createElement("button");
	b.id = `switch-${m.name}`;
	b.className = "switch";
	b.setAttribute("role", "switch");
	b.setAttribute("aria-checked", String(m.claimable));
	b.setAttribute("aria-label", `${m.name} takes claims`);
	b.title = m.claimable ? "Takes claims. Click to disable it" : "Disabled. Click to let it take claims";
	onClick(b, () => call(path(m, "settings"), { enabled: !m.claimable, quiet: m.quiet_hours ?? {} }),
		m.claimable && claims > 0 ? `Disable ${m.name}? The ${claims} claim(s) on it go on until they end, or you end them.` : "");
	return b;
}

// Quiet hours are never more than a few days off
function shortTime(t: string): string {
	return new Date(t).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" });
}

function status(m: Machine): HTMLElement {
	const pill = (cls: string, text: string): HTMLElement => el("span", `pill ${cls}`, text);
	if (!m.online) return pill("bad", `Offline, last seen ${m.last_seen}`);
	if (!m.claimable) return pill("", m.closed === undefined || m.closed === "disabled" ? "Disabled" : "Only listed");
	if (m.closed !== undefined) return pill("wait", "Quiet hours");
	if (m.warning !== undefined) return pill("wait", "No new claims");
	return m.free.threads > 0 && m.free.memory_gb >= 1
		? pill("good", `${m.free.threads} threads, ${Math.floor(m.free.memory_gb)} GB free`)
		: pill("wait", "Full");
}

// Without what only makes the name longer
function shortCPU(model: string): string {
	return model.replace(/\((R|TM)\)/g, "").replace(/ @ .*$| w\/ .*$| \d+-Core Processor$/, "").replace(/ CPU\b/, "").replace(/\s+/g, " ").trim();
}

function shortGPU(name: string): string {
	return (/\[(.+)\]$/.exec(name)?.[1] ?? name).replace(/^NVIDIA /, "");
}

// What the machine has of something, and next to it how much of that it used in the last hour
function resource(label: string, value: string, about: { text: string; full?: string }[], graph: Element | null): HTMLElement {
	const lines = about.map(({ text, full }) => {
		const line = el("div", "small dim cut", text);
		line.title = full ?? text;
		return line;
	});
	return el("div", "resource", el("div", "about", el("div", "", el("span", "label", label), el("strong", "", value)), ...lines), graph);
}

// Machines whose details are open
const open = new Set<string>();

function more(m: Machine): HTMLElement {
	const facts: [string, string][] = [
		["System", m.system.os],
		["CPU", m.cpu.generation === undefined ? "" : `${m.cpu.generation}, ${m.cpu.year ?? ""}`],
		["Disks", (m.disks ?? []).filter((d) => d.fs !== "tmpfs").map((d) => `${d.path}: ${d.free_gb.toFixed(0)} of ${d.total_gb.toFixed(0)} GB free`).join(", ")],
		["Busiest", (m.top_units ?? []).slice(0, 3).map((u) => `${u.name} (${u.cores_used} cores, ${u.memory_gb} GB)`).join(", ")],
		["Keeps", `${m.reserve.threads} threads, ${m.reserve.memory_gb} GB for itself`],
		["Priority", String(m.priority)],
		["Quiet", quietText(m.quiet_hours ?? {})],
		["Untrusted", !m.can_untrusted ? "can't take such claims" : m.untrusted ? "takes such claims" : "takes no such claims"],
		["Emulates", (m.cpu.emulated_archs ?? []).join(", ")],
	];
	const details = document.createElement("details");
	details.open = open.has(m.name);
	details.addEventListener("toggle", () => {
		if (details.open) open.add(m.name);
		else open.delete(m.name);
	});
	const summary = el("summary", "small dim", "Details");
	summary.id = `details-${m.name}`;
	details.append(summary, el("dl", "small", ...facts.filter(([, v]) => v !== "").flatMap(([k, v]) => [el("dt", "dim", k), el("dd", "", v)])));
	return details;
}

export function machine(m: Machine): HTMLElement {
	latest.set(m.name, m);
	const c = m.cpu;
	const mem = m.memory;
	const claims = m.claims ?? [];
	const threads = claims.reduce((n, x) => n + x.want.threads, 0);
	const requested = claims.reduce((n, x) => n + x.want.memory_gb, 0);
	const kind = [mem.type, mem.speed_mts === undefined ? undefined : `${mem.speed_mts}`].filter((x) => x !== undefined).join("-");
	const gpus = m.gpus ?? [];
	const busy = gpus.map((g) => g.busy_percent).filter((b) => b !== undefined);
	const stats = iconButton("chart", `Usage of ${m.name}`, () => {
		openMachineStats(m.name);
	});
	stats.id = `stats-${m.name}`;
	const cog = iconButton("cog", `Settings of ${m.name}`, () => {
		editMachine(m);
	});
	cog.id = `cog-${m.name}`;
	return el("div", m.online ? "card machine" : "card machine off",
		el("div", "head", el("h3", "", m.name), el("span", "tools", claimSwitch(m), stats, cog)),
		el("div", "", status(m), m.closes_at === undefined || m.closed !== undefined ? null : el("span", "small dim", ` quiet from ${shortTime(m.closes_at)}`)),
		m.warning === undefined ? null : el("p", "small warning", `⚠ ${m.warning}`),
		m.description === undefined ? null : el("p", "small dim", m.description),
		el("div", "resources",
			resource("CPU", `${m.load.cpu_percent.toFixed(0)}%`, [
				{ text: `${c.sockets > 1 ? `${c.sockets}× ` : ""}${shortCPU(c.model)}`, full: c.model },
				{ text: `${c.cores} cores, ${c.threads} threads` },
			], spark(m.name, "cpu")),
			resource("Memory", `${(mem.total_gb - mem.available_gb).toFixed(0)} of ${mem.total_gb.toFixed(0)} GB`, kind === "" ? [] : [{ text: kind }], spark(m.name, "memory")),
			// The graph is of the busiest one, so there's only one for all of them
			gpus.length === 0 ? null : resource("GPU", busy.length === 0 ? "" : `${Math.max(...busy)}%`,
				gpus.map((g) => {
					const vram = g.vram_gb === undefined ? "" : `${amount(g.vram_used_gb ?? 0)} of ${amount(g.vram_gb)} GB · `;
					return { text: `${vram}${shortGPU(g.name)}`, full: `${vram}${g.name}` };
				}), spark(m.name, "gpu"))),
		claims.length === 0 ? null : el("div", "claims",
			el("div", "small dim", `${claims.length} ${claims.length === 1 ? "claim" : "claims"}, requesting ${threads} threads and ${amount(requested)} GB`),
			el("ul", "", ...claims.map((x) => claimItem(x, "until")))),
		more(m));
}
