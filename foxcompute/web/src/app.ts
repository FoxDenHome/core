// The admin page: approves servers, shows the machines, and hands out tokens.
// Agents write much of what it shows, so text only ever goes in as text.

import { byId, call, el, when, type Child } from "./dom";
import { startUsage } from "./usage";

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
interface Claim {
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
interface Machine {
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
	gpus?: { name: string; vram_gb?: number; busy_percent?: number }[];
	disks?: { path: string; fs: string; free_gb: number; total_gb: number }[];
	system: { os: string; on_battery?: boolean };
	load: { cpu_percent: number };
	top_units?: { name: string; cores_used: number; memory_gb: number }[];
	claims?: Claim[];
	rental?: string;
}
interface Offer {
	provider: string;
	plan: string;
	kind: string;
	location: string;
	arch: string;
	threads: number;
	dedicated: boolean;
	cpu?: string;
	gpu?: string;
	memory_gb: number;
	disk_gb: number;
	price_hourly: number;
	currency: string;
}
interface Rental {
	id: string;
	token: string;
	agent: string;
	reason: string;
	name: string;
	offer: Offer;
	hours: number;
	max_cost: number;
	state: string;
	created: string;
	decided_by?: string;
	message?: string;
	ipv4?: string;
	expires?: string;
	extend_hours?: number;
	extend_reason?: string;
}
interface Token {
	id: string;
	name: string;
	created_by: string;
	created: string;
	last_used?: string;
}
interface State {
	user: string;
	url: string;
	nodes: Machine[];
	queue: Claim[];
	notes: { id: string; token: string; agent: string; text: string; created: string }[];
	servers: Rental[];
	history: Rental[];
	tokens: Token[];
	machine_tokens: Token[];
	orphans: { provider: string; server_id: string; request: string; ipv4: string }[];
	can_rent: string[];
}

function show(id: string, title: string, ...children: Child[]): void {
	byId(id).replaceChildren(...(children.length > 0 ? [el("h2", "", title), ...children.filter((c) => c !== null)] : []));
}

// Whether the error on the page is from it refreshing itself, and not from something that was clicked
let passing = false;

function fail(err: unknown): void {
	const box = byId("error");
	box.textContent = err instanceof Error ? err.message : String(err);
	box.hidden = false;
	passing = false;
}

// Goes away once refreshing works again, and leaves alone what a click brought up
function failRefresh(err: unknown): void {
	if (!byId("error").hidden && !passing) return;
	fail(err);
	passing = true;
}

function button(label: string, cls: string, act: () => Promise<unknown>, confirmText = ""): HTMLElement {
	const b = document.createElement("button");
	b.textContent = label;
	b.className = cls;
	b.addEventListener("click", () => {
		if (confirmText !== "" && !confirm(confirmText)) return;
		b.disabled = true;
		byId("error").hidden = true;
		act()
			.catch(fail)
			.finally(() => {
				b.disabled = false;
				refresh().catch(failRefresh);
			});
	});
	return b;
}

function money(v: number, currency: string, digits = 2): string {
	return `${v.toFixed(digits)} ${currency}`;
}

function describe(o: Offer): string {
	const parts = [
		`${o.provider} ${o.plan} in ${o.location}`,
		`${o.threads === 0 ? "?" : o.threads} ${o.dedicated ? "dedicated" : "shared"} threads (${o.arch}${o.cpu === undefined ? "" : `, ${o.cpu}`})`,
		`${o.memory_gb} GB RAM`,
		`${o.disk_gb} GB disk`,
	];
	if (o.gpu !== undefined) parts.push(o.gpu);
	return parts.join(" · ");
}

function approvals(s: State): void {
	const cards: Child[] = [];
	for (const r of s.servers) {
		if (r.state === "pending") {
			cards.push(
				el("div", "card ask",
					el("div", "head", el("h3", "", r.name), el("strong", "", `up to ${money(r.max_cost, r.offer.currency)}`)),
					el("p", "", describe(r.offer)),
					el("p", "", `${money(r.offer.price_hourly, r.offer.currency, 4)} an hour for ${r.hours} h, then it is deleted.`),
					el("p", "", `“${r.reason}”`),
					el("p", "dim small", `${r.agent} (${r.token}), ${when(r.created)}`),
					el("div", "row",
						button(`Rent for up to ${money(r.max_cost, r.offer.currency)}`, "go", () => call(`servers/${r.id}/approve`, { max_cost: r.max_cost })),
						button("Reject", "", () => {
							const reason = prompt("Why? The agent gets to read it.");
							return reason === null ? Promise.resolve() : call(`servers/${r.id}/reject`, { reason });
						}))));
		} else if (r.extend_hours !== undefined) {
			const hours = r.extend_hours;
			cards.push(
				el("div", "card ask",
					el("div", "head", el("h3", "", `${r.name}: ${hours} more hours`), el("strong", "", `up to ${money(hours * r.offer.price_hourly, r.offer.currency)}`)),
					el("p", "", `“${r.extend_reason ?? ""}”`),
					el("p", "dim small", `${r.agent} (${r.token}); it ends ${when(r.expires ?? "")} now`),
					el("div", "row",
						button("Extend", "go", () => call(`servers/${r.id}/extend`, { hours })),
						button("Refuse", "", () => call(`servers/${r.id}/refuse-extension`, { hours })))));
		}
	}
	show("approvals", "Waiting for you", ...(cards.length > 0 ? [el("div", "grid", ...cards)] : []));
	document.title = cards.length > 0 ? `(${cards.length}) foxcompute` : "foxcompute";
}

function bar(label: string, used: number, total: number, text: string): HTMLElement {
	const m = document.createElement("meter");
	m.max = total;
	m.value = used;
	m.high = total * 0.9;
	m.setAttribute("aria-label", `${label}: ${text}`);
	return el("div", "bar", el("span", "dim", label), m, el("span", "", text));
}

function claimText(c: Claim): string {
	const w = c.want;
	const upTo = (limit: number | undefined, request: number): string => (limit === undefined || limit <= request ? "" : ` (up to ${Number(limit.toFixed(1))})`);
	return `${c.local === true ? "runs outside of foxcompute, " : ""}${w.threads}${upTo(w.limit_threads, w.threads)} threads, ${w.memory_gb}${upTo(w.limit_memory_gb, w.memory_gb)} GB${w.gpu === true ? ", GPU" : ""}${w.exclusive === true ? ", exclusive" : ""}${w.untrusted === true ? ", untrusted" : ""}`;
}

function claimItem(c: Claim, until: string): HTMLElement {
	return el("li", "",
		el("div", "head", el("strong", "", c.agent), button("End", "small", () => call(`claims/${c.id}/release`, {}), c.local === true
			? `Forget what ${c.agent} announced? Its work isn't stopped, but others can claim its part of the machine.`
			: `End the claim of ${c.agent}? This kills what it runs and deletes its files.`)),
		el("div", "small", c.purpose),
		el("div", "dim small", `${claimText(c)} · ${until} ${when(c.expires)} · ${c.token}`));
}

const weekdays = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function quietText(q: Quiet): string {
	return (q.hours ?? []).map((h) => `${h.from} to ${h.to}${h.days === undefined ? "" : ` (${h.days.map((d) => weekdays[d] ?? "?").join(", ")})`}`).join("; ");
}

function save(m: Machine, enabled: boolean, quiet: Quiet): Promise<unknown> {
	return call(`nodes/${encodeURIComponent(m.name)}/settings`, { enabled, quiet });
}

// A dialog, as the page behind it is drawn anew every few seconds
function edit(title: string, about: string, content: HTMLElement, store: () => Promise<unknown>, ...more: HTMLElement[]): void {
	const dialog = byId("dialog");
	if (!(dialog instanceof HTMLDialogElement)) throw new Error("#dialog is no dialog");
	const problem = el("p", "warn", "");
	const ok = document.createElement("button");
	ok.textContent = "Save";
	ok.className = "go";
	ok.addEventListener("click", () => {
		const act = async (): Promise<void> => {
			await store();
			dialog.close();
			await refresh();
		};
		act().catch((err: unknown) => {
			problem.textContent = err instanceof Error ? err.message : String(err);
		});
	});
	const cancel = document.createElement("button");
	cancel.textContent = "Cancel";
	cancel.addEventListener("click", () => {
		dialog.close();
	});
	dialog.replaceChildren(el("h3", "", title), el("p", "small dim", about), content, problem, el("div", "row", ok, ...more, cancel));
	dialog.showModal();
}

function editDescription(m: Machine): Promise<void> {
	const text = document.createElement("textarea");
	text.value = m.description ?? "";
	text.rows = 5;
	text.maxLength = 1000;
	text.setAttribute("aria-label", "Description");
	edit(`Description of ${m.name}`, "What agents should know about it, such as what it is good for. They all get to read it.", text,
		() => call(`nodes/${encodeURIComponent(m.name)}/description`, { description: text.value }));
	return Promise.resolve();
}

function editReserve(m: Machine): Promise<void> {
	const number = (value: number, most: number, step: string): HTMLInputElement => {
		const i = document.createElement("input");
		i.type = "number";
		i.min = "0";
		i.max = String(most);
		i.step = step;
		i.value = String(value);
		return i;
	};
	const threads = number(m.reserve.threads, m.cpu.threads, "1");
	const memory = number(m.reserve.memory_gb, m.memory.total_gb, "any");
	const read = (i: HTMLInputElement, what: string): number => {
		if (i.value === "" || !i.checkValidity()) throw new Error(`${what}: ${i.validationMessage === "" ? "enter a number" : i.validationMessage}`);
		return i.valueAsNumber;
	};
	edit(`What ${m.name} keeps for itself`,
		"Claims can't request this. Count in what its own services use. Claims that are on it already keep what they requested.",
		el("div", "row",
			el("label", "", threads, ` of ${m.cpu.threads} threads`),
			el("label", "", memory, ` of ${m.memory.total_gb} GB of memory`)),
		async () => call(`nodes/${encodeURIComponent(m.name)}/reserve`, { reserve: { threads: read(threads, "Threads"), memory_gb: read(memory, "Memory") } }));
	return Promise.resolve();
}

function editPriority(m: Machine): Promise<void> {
	const priority = document.createElement("input");
	priority.type = "number";
	priority.min = "0.01";
	priority.max = "100";
	priority.step = "any";
	priority.value = String(m.priority);
	priority.setAttribute("aria-label", "Priority");
	edit(`Priority of ${m.name}`, "How eagerly the hub picks it over others that fit, too: 1 is normal, less is for machines to spare.", priority,
		async () => {
			if (priority.value === "" || !priority.checkValidity()) throw new Error(priority.validationMessage === "" ? "Enter a number" : priority.validationMessage);
			return call(`nodes/${encodeURIComponent(m.name)}/priority`, { priority: priority.valueAsNumber });
		});
	return Promise.resolve();
}

function editQuiet(m: Machine): Promise<void> {
	const zone = m.quiet_hours?.zone ?? Intl.DateTimeFormat().resolvedOptions().timeZone;
	const rows = el("div", "");
	const read: (() => Hours | null)[] = [];
	const add = (h: Hours): void => {
		const time = (value: string, label: string): HTMLInputElement => {
			const i = document.createElement("input");
			i.type = "time";
			i.value = value;
			i.setAttribute("aria-label", label);
			return i;
		};
		const from = time(h.from, "From");
		const to = time(h.to, "To");
		const boxes = weekdays.map((_, d) => {
			const i = document.createElement("input");
			i.type = "checkbox";
			i.checked = h.days === undefined || h.days.includes(d);
			return i;
		});
		const remove = document.createElement("button");
		remove.textContent = "Remove";
		const row = el("div", "hours",
			el("div", "row", from, "to", to, remove),
			el("div", "row small", ...weekdays.map((name, d) => el("label", "", boxes[d] ?? null, ` ${name}`))));
		remove.addEventListener("click", () => {
			row.remove();
		});
		rows.append(row);
		read.push(() => {
			if (!row.isConnected) return null;
			const days = weekdays.map((_, d) => d).filter((d) => boxes[d]?.checked === true);
			if (days.length === 0) throw new Error("Pick at least one day, or remove the hours.");
			return days.length === 7 ? { from: from.value, to: to.value } : { from: from.value, to: to.value, days };
		});
	};
	const old = m.quiet_hours?.hours ?? [];
	for (const h of old.length > 0 ? old : [{ from: "22:00", to: "08:00" }]) add(h);
	const more = document.createElement("button");
	more.textContent = "Add more hours";
	more.addEventListener("click", () => {
		add({ from: "22:00", to: "08:00" });
	});
	edit(`Quiet hours of ${m.name}`,
		`It takes no new claims then, and those made before have to fit in before. Claims that are on it already go on until they end, or you end them. Days are those the hours start on. Times are in ${zone}.`,
		rows,
		() => save(m, m.claimable, { zone, hours: read.map((f) => f()).filter((h) => h !== null) }),
		more);
	return Promise.resolve();
}

function machine(m: Machine): HTMLElement {
	const c = m.cpu;
	const claims = m.claims ?? [];
	const claimedThreads = claims.reduce((n, x) => n + x.want.threads, 0);
	const mem = m.memory;
	const kind = [mem.type, mem.speed_mts === undefined ? undefined : `${mem.speed_mts}`].filter((x) => x !== undefined).join("-");
	const status = !m.online
		? el("span", "warn", `last seen ${m.last_seen}`)
		: m.claimable && m.closed !== undefined
			? el("span", "warn", "quiet hours")
			: m.claimable && m.warning !== undefined
				? el("span", "warn", "no new claims")
				: el("span", m.claimable ? "on" : "dim", m.claimable ? `${m.free.threads} threads, ${Math.floor(m.free.memory_gb)} GB free` : m.closed ?? "disabled");
	const quiet = m.quiet_hours ?? {};
	const closing = m.closes_at === undefined ? "" : `, next ${when(m.closes_at)}`;
	return el("div", m.online ? "card" : "card off",
		el("div", "head", el("h3", "", m.name), el("span", "small", status)),
		m.warning === undefined ? null : el("p", "small warning", `⚠ ${m.warning}`),
		m.description === undefined ? null : el("p", "small dim", m.description),
		el("p", "small", `${c.sockets > 1 ? `${c.sockets}× ` : ""}${c.model}, ${c.cores} cores, ${c.threads} threads`,
			c.generation === undefined ? null : ` · ${c.generation}, ${c.year ?? ""}`,
			c.emulated_archs === undefined ? null : ` · emulates ${c.emulated_archs.join(", ")}`),
		...(m.gpus ?? []).map((g) => el("p", "small", `${g.name}${g.vram_gb === undefined ? "" : `, ${g.vram_gb} GB`}${g.busy_percent === undefined ? "" : `, ${g.busy_percent}% busy`}`)),
		bar("CPU", m.load.cpu_percent, 100, `${m.load.cpu_percent}% busy`),
		bar("Requested", claimedThreads, c.threads, `${claimedThreads} of ${c.threads} threads`),
		bar("Memory", mem.total_gb - mem.available_gb, mem.total_gb, `${(mem.total_gb - mem.available_gb).toFixed(0)} of ${mem.total_gb.toFixed(0)} GB`),
		el("p", "small dim", [kind, ...(m.disks ?? []).filter((d) => d.fs !== "tmpfs").map((d) => `${d.path}: ${d.free_gb.toFixed(0)} GB free`), m.system.os].filter((x) => x !== "").join(" · ")),
		(m.top_units ?? []).length === 0 ? null : el("p", "small dim", `Busiest: ${(m.top_units ?? []).slice(0, 3).map((u) => `${u.name} (${u.cores_used} cores, ${u.memory_gb} GB)`).join(", ")}`),
		el("p", "small dim", `Keeps ${m.reserve.threads} threads, ${m.reserve.memory_gb} GB for itself · priority ${m.priority}${m.can_untrusted ? ` · ${m.untrusted ? "takes" : "no"} untrusted claims` : ""}`),
		(quiet.hours ?? []).length === 0 ? null : el("p", "small", `Quiet ${quietText(quiet)}${closing}`),
		claims.length === 0 ? null : el("ul", "", ...claims.map((x) => claimItem(x, "until"))),
		el("div", "row",
			button(m.claimable ? "Disable" : "Enable", "small", () => save(m, !m.claimable, quiet),
				m.claimable && claims.length > 0 ? `Disable ${m.name}? The ${claims.length} claim(s) on it go on until they end, or you end them.` : ""),
			button("Description", "small", () => editDescription(m)),
			button("Reserve", "small", () => editReserve(m)),
			button("Priority", "small", () => editPriority(m)),
			m.can_untrusted ? button(m.untrusted ? "Refuse untrusted" : "Allow untrusted", "small", () => call(`nodes/${encodeURIComponent(m.name)}/untrusted`, { untrusted: !m.untrusted }),
				m.untrusted ? "" : `Let ${m.name} take claims for untrusted code? They are kept off private addresses and its own, but reach every public one, also those of services on it.`) : null,
			button("Quiet hours", "small", () => editQuiet(m)),
			m.rental !== undefined ? null : button("Delete", "small", () => call(`nodes/${encodeURIComponent(m.name)}/delete`, {}),
				`Delete ${m.name}?${claims.length > 0 ? ` This ends the ${claims.length} claim(s) on it.` : ""} To add it again, it needs a new token, unless it uses the one our machines share.`)));
}

function servers(s: State): void {
	const cards: Child[] = s.servers.filter((r) => r.state !== "pending").map((r) =>
		el("div", "card",
			el("div", "head", el("h3", "", r.name), el("span", "", r.state)),
			el("p", "small", describe(r.offer)),
			el("p", "small", `${r.ipv4 === undefined ? "" : `root@${r.ipv4} · `}${r.state === "deleting" ? "being deleted" : `will be deleted ${when(r.expires ?? "")}${r.state === "creating" ? ", or later if it isn't handed over yet" : ""}`} · up to ${money(r.max_cost, r.offer.currency)}`),
			r.message === undefined ? null : el("p", "small warn", r.message),
			el("p", "small", `“${r.reason}”`),
			el("p", "small dim", `${r.agent} (${r.token}), approved by ${r.decided_by ?? "?"}`),
			r.state === "deleting" ? null : el("div", "row", button("Delete now", "", () => call(`servers/${r.id}/end`, {}), `Delete ${r.name} and everything on it?`))));
	for (const o of s.orphans) {
		cards.push(el("div", "card ask",
			el("h3", "warn", `Unknown server at ${o.provider}`),
			el("p", "small", `${o.server_id} (${o.ipv4}) has foxcompute's label, but belongs to no request (${o.request}). It costs money: delete it in ${o.provider}'s console if nobody needs it.`)));
	}
	const none = s.can_rent.length === 0 ? "No provider has credentials yet, so nothing can be rented." : `None. Agents can ask for servers at ${s.can_rent.join(" and ")}.`;
	show("servers", "Rented servers", cards.length > 0 ? el("div", "grid", ...cards) : el("p", "dim", none));
}

interface TokenList {
	section: string;
	title: string;
	about: string;
	path: string; // of the API
	// Of the field for its name; null if it gets one when it is used
	name: { label: string; placeholder: string } | null;
	action: string;
	revoke: (t: Token) => Promise<unknown>;
	// How to use a new one
	usage: (s: State, name: string, token: string) => Child[];
	// The token that was just made, which is shown only this once
	fresh: { name: string; token: string } | null;
}

const machineTokens: TokenList = {
	section: "machine-tokens",
	title: "Adding a machine",
	about: "For Linux with systemd that isn't NixOS, and Macs with Apple silicon, which are only listed. Each token is for one machine: the first that uses it.",
	path: "machine-tokens",
	name: null,
	action: "Add a machine",
	revoke: (t) => call(`machine-tokens/${t.id}/delete`, {}),
	usage: (s, _, token) => [
		el("p", "", `Run this on the new machine. It asks before it changes anything. The token isn't shown again.`),
		el("pre", "", `curl -fsSL ${s.url}/agent/install.sh | FOXCOMPUTE_TOKEN=${token} sudo --preserve-env=FOXCOMPUTE_TOKEN bash`),
	],
	fresh: null,
};

const agentTokens: TokenList = {
	section: "tokens",
	title: "Agents' tokens",
	about: "They let agents look, claim, and ask for servers. They can't approve anything.",
	path: "tokens",
	name: { label: "Name of the new token", placeholder: "Name, such as fennec" },
	action: "Make a token",
	revoke: (t) => call("tokens/delete", { name: t.name }),
	usage: (s, name, token) => [
		el("p", "", `Run this where ${name} is for. The token isn't shown again.`),
		el("pre", "", `claude mcp add --scope user --transport http foxcompute ${s.url}/mcp --header "Authorization: Bearer ${token}"`),
		el("p", "", "Or put the token itself into ~/.config/foxcompute/token there, for claim.py."),
	],
	fresh: null,
};

function tokens(s: State, list: TokenList, all: Token[]): void {
	if (byId(list.section).contains(document.activeElement) && document.activeElement instanceof HTMLInputElement) return;
	const name = list.name === null ? null : document.createElement("input");
	if (name !== null && list.name !== null) {
		name.placeholder = list.name.placeholder;
		name.setAttribute("aria-label", list.name.label);
		name.maxLength = 64;
	}
	show(list.section, list.title,
		el("p", "dim small", list.about),
		list.fresh === null ? null : el("div", "card ask",
			...list.usage(s, list.fresh.name, list.fresh.token),
			button("Done", "", () => {
				list.fresh = null;
				return Promise.resolve();
			})),
		el("ul", "", ...all.map((t) =>
			el("li", "head",
				el("span", "", el("strong", "", t.name === "" ? "No machine yet" : t.name), el("span", "dim small", ` by ${t.created_by}, ${when(t.created)}; ${t.last_used === undefined ? "never used" : `last used ${when(t.last_used)}`}`)),
				button("Revoke", "small", () => list.revoke(t), t.name === "" ? "Revoke this unused token?" : `Revoke the token of ${t.name}?`)))),
		el("div", "row", name, button(list.action, "", async () => {
			const wanted = name?.value.trim() ?? "";
			const r = await call(list.path, { name: wanted });
			if (typeof r === "object" && r !== null && "token" in r && typeof r.token === "string") list.fresh = { name: wanted, token: r.token };
		})));
}

// Made only once, so that refreshing the page doesn't undo a selection in it
function updating(s: State): void {
	if (byId("update").hasChildNodes()) return;
	const command = document.createElement("input");
	command.readOnly = true;
	command.className = "command";
	command.value = `curl -fsSL ${s.url}/agent/install.sh | sudo bash`;
	command.setAttribute("aria-label", "Command that updates a machine");
	command.addEventListener("focus", () => command.select());
	const copy = button("Copy", "", async () => {
		await navigator.clipboard.writeText(command.value);
		copy.textContent = "Copied";
		setTimeout(() => (copy.textContent = "Copy"), 2000);
	});
	show("update", "Updating a machine",
		el("p", "dim small", "For machines that were added here. It needs no token, asks nothing, and leaves running claims alone. Our NixOS hosts update with their deploys."),
		el("div", "row", command, copy));
}

function render(s: State): void {
	byId("user").textContent = s.user;
	approvals(s);
	show("machines", "Machines", s.nodes.length > 0 ? el("div", "grid", ...s.nodes.map(machine)) : el("p", "dim", "No machine has reported yet."));
	servers(s);
	show("queue", "Queue", ...(s.queue.length > 0 ? [el("ul", "", ...s.queue.map((c) => claimItem(c, "waits until")))] : []));
	show("notes", "Notes", ...(s.notes.length > 0 ? [el("ul", "", ...s.notes.map((n) =>
		el("li", "", el("div", "head", el("strong", "", n.agent), button("Delete", "small", () => call(`notes/${n.id}/delete`, {}))),
			el("div", "", n.text), el("div", "dim small", `${n.token}, ${when(n.created)}`))))] : []));
	tokens(s, machineTokens, s.machine_tokens);
	updating(s);
	tokens(s, agentTokens, s.tokens);
	show("history", "Earlier requests", ...(s.history.length > 0 ? [el("ul", "", ...s.history.map((r) =>
		el("li", "", el("strong", "", r.name), ` ${r.state}${r.message === undefined ? "" : `: ${r.message}`}`,
			el("div", "dim small", `${describe(r.offer)} · ${r.agent} · ${when(r.created)}${r.decided_by === undefined ? "" : ` · decided by ${r.decided_by}`}`))))] : []));
}

function isState(v: unknown): v is State {
	return typeof v === "object" && v !== null && "nodes" in v && Array.isArray(v.nodes) && "servers" in v && Array.isArray(v.servers);
}

async function refresh(): Promise<void> {
	const s = await call("state");
	if (!isState(s)) throw new Error("The hub sent something else than its state.");
	render(s);
	if (passing) byId("error").hidden = true;
}

async function loop(): Promise<void> {
	if (!document.hidden) await refresh().catch(failRefresh);
	setTimeout(() => void loop(), 5000);
}

startUsage(failRefresh);
void loop();
