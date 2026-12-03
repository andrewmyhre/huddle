/** The Projects page the accordion's "All projects" link goes to. */
export const ALL_PROJECTS_HREF = '/projects';

/**
 * A plain left click on a row's link goes by `goto` without scrolling the page (what the popouts it replaced did), and
 * anything else (a modified click, a middle click) is left to the browser so "open in a new tab" still works.
 * Returns whether it took the click.
 */
export function followLink(e: MouseEvent, go: (href: string, opts: { noScroll: boolean }) => unknown, href: string): boolean {
	if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return false;
	e.preventDefault();
	void go(href, { noScroll: true });
	return true;
}
