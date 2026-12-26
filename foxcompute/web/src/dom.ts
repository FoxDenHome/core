// What all of the page uses.

export type Child = Node | string | null;

export function el(tag: string, cls: string, ...children: Child[]): HTMLElement {
	const e = document.createElement(tag);
	if (cls !== "") e.className = cls;
	for (const c of children) if (c !== null) e.append(c);
	return e;
}

export function svg(tag: string, attributes: Record<string, string | number>, ...children: (Node | string)[]): SVGElement {
	const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
	for (const [k, v] of Object.entries(attributes)) e.setAttribute(k, String(v));
	e.append(...children);
	return e;
}

export function byId(id: string): HTMLElement {
	const e = document.getElementById(id);
	if (e === null) throw new Error(`no #${id}`);
	return e;
}

export async function call(path: string, body?: object): Promise<unknown> {
	const r = await fetch(`/api/${path}`, {
		redirect: "error", // to the login
		...(body === undefined ? {} : { method: "POST", body: JSON.stringify(body) }),
	}).catch(() => {
		throw new Error("Can't reach the hub. Reload the page if you've been logged out.");
	});
	if (!r.ok) throw new Error(await problem(r));
	return r.json();
}

// The hub says what is wrong in plain text. Anything else is an error page of the web server before it.
async function problem(r: Response): Promise<string> {
	if (r.headers.get("Content-Type")?.startsWith("text/plain") === true) {
		const text = (await r.text()).trim();
		if (text !== "") return text;
	}
	return r.status >= 502 && r.status <= 504 ? `The hub didn't answer (${r.status}). It may be restarting.` : `The request failed (${r.status}).`;
}

export function when(t: string): string {
	return new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
}
