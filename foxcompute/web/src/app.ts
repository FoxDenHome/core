// The admin page: approves servers, shows the machines, and hands out tokens.
// Agents write much of what it shows, so text only ever goes in as text.

import { byId, call, el, when, type Child } from "./dom";
import { claimItem, machine, type Claim, type Machine } from "./machines";
import { button, clearRefreshError, failRefresh, fold, onRefresh, rememberFolds } from "./page";
import { iconButton, openMachineStats, reading, startRecent } from "./usage";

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
	gone: string[];
}

function show(id: string, title: string, ...children: Child[]): void {
	byId(id).replaceChildren(...(children.length > 0 ? [el("h2", "", title), ...children.filter((c) => c !== null)] : []));
}

// Of a section whose title is in the page already, or that has a smaller one
function fill(id: string, title: string, ...children: Child[]): void {
	byId(id).replaceChildren(...[title === "" ? null : el("h3", "", title), ...children].filter((c) => c !== null));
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
	title: string; // "" if it is the only one in its fold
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
	title: "Add",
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
	title: "",
	about: "They let agents look, claim, and ask for servers. They can't approve anything.",
	path: "tokens",
	name: { label: "Name of the new token", placeholder: "Name, such as fennec" },
	action: "Make a token",
	revoke: (t) => call("tokens/delete", { name: t.name }),
	usage: (s, name, token) => [
		el("p", "", `Run this where ${name} is for. The token isn't shown again.`),
		el("pre", "", `claude mcp add --scope user --transport http foxcompute ${s.url}/mcp --header "Authorization: Bearer ${token}"`),
		el("p", "", "Or for Codex, whose own command for this can't take a token:"),
		// `codex mcp add` only takes the name of an environment variable for the token, so this writes
		// the config itself. An old entry has to be removed first (codex mcp remove foxcompute): if there
		// is one, the command only says so, as Codex doesn't start with a duplicate.
		el("pre", "", [
			"grep -qsF '[mcp_servers.foxcompute]' ~/.codex/config.toml &&",
			"  echo 'Nothing changed: Codex already has foxcompute. Run this first: codex mcp remove foxcompute' ||",
			`  printf '%s\\n' '' '[mcp_servers.foxcompute]' 'url = "${s.url}/mcp"' 'http_headers = { Authorization = "Bearer ${token}" }' >> ~/.codex/config.toml`,
		].join("\n")),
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
	fill(list.section, list.title,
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
	fill("update", "Update",
		el("p", "dim small", "For machines that were added here. It needs no token, asks nothing, and leaves running claims alone. Our NixOS hosts update with their deploys."),
		el("div", "row", command, copy));
}

function machines(s: State): void {
	if (reading("machines")) return; // not under the pointer of someone who reads a graph
	const focused = document.activeElement?.id ?? "";
	const legend = el("div", "legend small dim",
		el("span", "", "The last hour:"),
		el("span", "", el("span", "key cpu"), "CPU"),
		el("span", "", el("span", "key memory"), "memory"),
		el("span", "", el("span", "key gpu"), "GPU"),
		el("span", "", el("span", "key requested"), "requested by claims"));
	show("machines", "Machines", ...(s.nodes.length > 0 ? [legend, el("div", "grid", ...s.nodes.map(machine))] : [el("p", "dim", "No machine has reported yet.")]),
		s.gone.length === 0 ? null : el("p", "row small dim", "No longer listed:", ...s.gone.map((name) =>
			el("span", "gone", name, iconButton("chart", `Usage of ${name}`, () => {
				openMachineStats(name);
			})))));
	if (focused !== "") document.getElementById(focused)?.focus({ preventScroll: true });
}

function render(s: State): void {
	byId("user").textContent = s.user;
	approvals(s);
	machines(s);
	servers(s);
	show("queue", "Queue", ...(s.queue.length > 0 ? [el("ul", "", ...s.queue.map((c) => claimItem(c, "waits until")))] : []));
	fold("notes-fold", String(s.notes.length), s.notes.length > 0);
	fill("notes", "", el("ul", "", ...s.notes.map((n) =>
		el("li", "", el("div", "head", el("strong", "", n.agent), button("Delete", "small", () => call(`notes/${n.id}/delete`, {}))),
			el("div", "", n.text), el("div", "dim small", `${n.token}, ${when(n.created)}`)))));
	const unused = s.machine_tokens.filter((t) => t.name === "").length;
	fold("machine-fold", unused === 0 ? "" : `${unused} unused ${unused === 1 ? "token" : "tokens"}`);
	tokens(s, machineTokens, s.machine_tokens);
	updating(s);
	fold("tokens-fold", String(s.tokens.length));
	tokens(s, agentTokens, s.tokens);
	fold("history-fold", String(s.history.length), s.history.length > 0);
	fill("history", "", el("ul", "", ...s.history.map((r) =>
		el("li", "", el("strong", "", r.name), ` ${r.state}${r.message === undefined ? "" : `: ${r.message}`}`,
			el("div", "dim small", `${describe(r.offer)} · ${r.agent} · ${when(r.created)}${r.decided_by === undefined ? "" : ` · decided by ${r.decided_by}`}`)))));
}

function isState(v: unknown): v is State {
	return typeof v === "object" && v !== null && "nodes" in v && Array.isArray(v.nodes) && "servers" in v && Array.isArray(v.servers) && "gone" in v && Array.isArray(v.gone);
}

async function refresh(): Promise<void> {
	const s = await call("state");
	if (!isState(s)) throw new Error("The hub sent something else than its state.");
	render(s);
	clearRefreshError();
}

async function loop(): Promise<void> {
	if (!document.hidden) await refresh().catch(failRefresh);
	setTimeout(() => void loop(), 5000);
}

onRefresh(refresh);
rememberFolds();
startRecent(failRefresh);
void loop();
