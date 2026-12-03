/**
 * Select items (IMM-2943): the sessions pane's multi-select. `on` shows a checkbox on each row (a click on a row then
 * ticks it instead of opening it); `picked` is the chosen session ids. The ids are kept rather than rows, so a poll
 * that hands over fresh row objects keeps the selection, and `prune` drops ids that left the list.
 */
export class SessionSelection {
	on = $state(false);
	picked: Record<string, true> = $state({});

	count = $derived(Object.keys(this.picked).length);

	/** Turn select mode on or off; leaving it clears the selection. */
	toggle(): void {
		this.on = !this.on;
		if (!this.on) this.picked = {};
	}

	pick(id: string, on: boolean): void {
		const next = { ...this.picked };
		if (on) next[id] = true;
		else delete next[id];
		this.picked = next;
	}

	/** Tick or untick every one of `ids`, leaving other picks alone. */
	pickAll(ids: readonly string[], on: boolean): void {
		const next = { ...this.picked };
		for (const id of ids) {
			if (on) next[id] = true;
			else delete next[id];
		}
		this.picked = next;
	}

	/** Forget picks that are no longer in `ids`. */
	prune(ids: readonly string[]): void {
		const here = new Set(ids);
		const stale = Object.keys(this.picked).filter((id) => !here.has(id));
		if (stale.length === 0) return;
		const next = { ...this.picked };
		for (const id of stale) delete next[id];
		this.picked = next;
	}

	clear(): void {
		this.picked = {};
	}
}
