/**
 * The section menus' shared rules (IMM-2941, step D of IMM-2937): what a menu entry is, and when `Esc` means Back.
 */
export type SectionMenuItem = {
	/** A stable key, also the entry's id in tests. */
	key: string;
	label: string;
	href: string;
	/** Marks the entry as the open one (`aria-current="page"`). */
	current?: boolean;
	/** A small uppercase label over this entry and the ones after it, until the next group. Only where tabs grouped. */
	group?: string;
};

/** Where Back goes: the Sessions page. */
export const BACK_HREF = '/';

/**
 * Whether an `Esc` key press means Back. Not when something else has already used it (`defaultPrevented`, which a
 * dialog's or a menu's own handler sets), not while the person types in a field (a text box, a select, an editable
 * region), not with a modifier held, and not while a dialog is open anywhere on the page: its own `Esc` closes it.
 */
export function escMeansBack(e: KeyboardEvent, doc: Document = document): boolean {
	if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing) return false;
	if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return false;
	const t = e.target instanceof Element ? e.target : null;
	if (t?.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])')) return false;
	if (doc.querySelector('dialog[open], [role="dialog"], [role="alertdialog"], [aria-modal="true"]')) return false;
	return true;
}
