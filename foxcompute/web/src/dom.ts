// What all of the page uses.

export type Child = Node | string | null;

export function el(tag: string, cls: string, ...children: Child[]): HTMLElement {
	const e = document.createElement(tag);
	if (cls !== "") e.className = cls;
	for (const c of children) if (c !== null) e.append(c);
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
	if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
	return r.json();
}

export function when(t: string): string {
	return new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
}
