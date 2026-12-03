import { untrack, type Snippet } from 'svelte';

/**
 * The left pane's content registry (IMM-2938). A page, or a section's layout, renders `<LeftPane>...</LeftPane>`
 * (components/LeftPane.svelte) and that registers a snippet here; the shell draws the newest registration in the
 * pane above the footer, and the default navigation list when there is none. The shell never imports a page, so the
 * sessions list (step B) and the section menus (step D) plug in without editing it.
 *
 * Which one wins does not depend on which effect ran first: a registration has a `level`, 'page' (the default) or
 * 'section' (a layout's menu for every page under it). A page's beats a section's wherever both exist, so a section
 * menu shows only on the pages that register none; among the same level the newest wins, and the one under it comes
 * back when it goes away.
 */
export type LeftPaneLevel = 'section' | 'page';
export type LeftPaneEntry = { id: number; content: Snippet<[]>; label: string; level: LeftPaneLevel };

class LeftPane {
	private entries = $state<LeftPaneEntry[]>([]);
	private next = 1;

	/** The registration that wins, or null for the default navigation list: a page's over a section's, then the newest. */
	get current(): LeftPaneEntry | null {
		let best: LeftPaneEntry | null = null;
		for (const e of this.entries) if (!best || e.level === best.level || e.level === 'page') best = e;
		return best;
	}

	/** Register a snippet; `label` names the pane for assistive technology. Returns the function that removes it. */
	register(content: Snippet<[]>, label = 'Navigation', level: LeftPaneLevel = 'page'): () => void {
		const id = this.next++;
		// Untracked: registering from an $effect must not make that effect depend on the list it writes.
		untrack(() => (this.entries = [...this.entries, { id, content, label, level }]));
		return () => {
			this.entries = this.entries.filter((e) => e.id !== id);
		};
	}

	/** Drop every registration (a test, and a sign-out). */
	clear(): void {
		this.entries = [];
	}
}

export const leftPane = new LeftPane();
