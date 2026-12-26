// Buttons, errors and dialogs.

import { byId, el } from "./dom";

let refresh = (): Promise<void> => Promise.resolve();

// What draws the page anew after something was changed
export function onRefresh(f: () => Promise<void>): void {
	refresh = f;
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
export function failRefresh(err: unknown): void {
	if (!byId("error").hidden && !passing) return;
	fail(err);
	passing = true;
}

export function clearRefreshError(): void {
	if (passing) byId("error").hidden = true;
}

// Makes a button do something that changes the page
export function onClick(b: HTMLButtonElement, act: () => Promise<unknown>, confirmText = ""): void {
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
}

export function button(label: string, cls: string, act: () => Promise<unknown>, confirmText = ""): HTMLButtonElement {
	const b = document.createElement("button");
	b.textContent = label;
	b.className = cls;
	onClick(b, act, confirmText);
	return b;
}

export function dialog(id: string): HTMLDialogElement {
	const d = byId(id);
	if (!(d instanceof HTMLDialogElement)) throw new Error(`#${id} is no dialog`);
	return d;
}

// A dialog, as the page behind it is drawn anew every few seconds
export function edit(title: string, content: HTMLElement[], store: () => Promise<unknown>, remove?: { label: string; confirm: string; act: () => Promise<unknown> }): void {
	const box = dialog("dialog");
	const problem = el("p", "warn", "");
	problem.setAttribute("role", "alert");
	const act = (label: string, cls: string, f: () => Promise<unknown>, confirmText = ""): HTMLButtonElement => {
		const b = document.createElement("button");
		b.type = "button";
		b.textContent = label;
		b.className = cls;
		b.addEventListener("click", () => {
			if (confirmText !== "" && !confirm(confirmText)) return;
			b.disabled = true;
			problem.textContent = "";
			f()
				.then(async () => {
					box.close();
					await refresh().catch(failRefresh);
				})
				.catch((err: unknown) => {
					problem.textContent = err instanceof Error ? err.message : String(err);
				})
				.finally(() => {
					b.disabled = false;
				});
		});
		return b;
	};
	const cancel = document.createElement("button");
	cancel.textContent = "Cancel";
	cancel.addEventListener("click", () => {
		box.close();
	});
	box.replaceChildren(el("h3", "", title), ...content, problem,
		el("div", "row", act("Save", "go", store), cancel,
			remove === undefined ? null : act(remove.label, "danger", remove.act, remove.confirm)));
	box.showModal();
}

// A section that can be closed, which the browser remembers. The note beside its title says what is
// in it, and it is hidden if there is nothing to show.
export function fold(id: string, note: string, shown = true): void {
	const d = byId(id);
	d.hidden = !shown;
	const about = d.querySelector("summary > span");
	if (about !== null) about.textContent = note;
}

export function rememberFolds(): void {
	for (const d of byId("folds").querySelectorAll<HTMLDetailsElement>(":scope > details")) {
		const key = `fold:${d.id}`;
		const was = localStorage.getItem(key);
		if (was !== null) d.open = was === "open";
		d.addEventListener("toggle", () => {
			localStorage.setItem(key, d.open ? "open" : "closed");
		});
	}
}
