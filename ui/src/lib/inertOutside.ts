/**
 * Make everything outside `el` inert while a modal is open (IMM-2490, shared with ConfirmDialog by IMM-2787): from
 * `el` up to the body, every sibling on the way gets `inert`, so neither a pointer, the keyboard nor a screen reader
 * reaches the page behind. Siblings that were inert already are left as they were. Content that appears beside that
 * path while it is open (an error line, a toast) is made inert as it arrives. Returns the function that restores it.
 */
export function inertOutside(el: Element): () => void {
	const made: Element[] = [];
	const path: Element[] = [];
	for (let e: Element | null = el; e && e !== document.body; e = e.parentElement) path.push(e);
	const quiet = (sib: Element) => {
		if (path.includes(sib) || sib.hasAttribute('inert')) return;
		sib.setAttribute('inert', '');
		made.push(sib);
	};
	for (const e of path) for (const sib of e.parentElement?.children ?? []) quiet(sib);
	const mo =
		typeof MutationObserver === 'undefined'
			? undefined
			: new MutationObserver((records) => {
					for (const r of records) for (const n of r.addedNodes) if (n instanceof Element) quiet(n);
				});
	for (const e of path) if (e.parentElement) mo?.observe(e.parentElement, { childList: true });
	return () => {
		mo?.disconnect();
		for (const m of made) m.removeAttribute('inert');
	};
}
