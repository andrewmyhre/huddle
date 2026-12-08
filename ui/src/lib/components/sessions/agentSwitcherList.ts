import type { ChromeAgent } from './sessionChrome.svelte';

/** How many ended sub-agents the switcher lists before the rest fold behind "N finished" (IMM-3115). */
export const RECENT_ENDED = 5;

/** Whether a sub-agent in status has ended: it will not run again (a dispatched child is single-reply). */
export function agentEnded(status: string): boolean {
	return status === 'stopped' || status === 'failed' || status === 'interrupted';
}

/**
 * The switcher's sections (IMM-3115): the live sub-agents first, in the order given (oldest dispatch first), then at
 * most RECENT_ENDED ended ones, most recently ended first, then the rest of the ended ones, which the switcher folds
 * behind an expander. An ended agent with no end time sorts after those with one, newest dispatch first. Ended
 * sub-agents are deleted by the server after a retention, so the folded list stays bounded.
 */
export function switcherSections(agents: readonly ChromeAgent[]): { live: ChromeAgent[]; recent: ChromeAgent[]; older: ChromeAgent[] } {
	const live: ChromeAgent[] = [];
	const ended: { a: ChromeAgent; i: number; at: number }[] = [];
	agents.forEach((a, i) => {
		if (agentEnded(a.status)) {
			const at = a.endedAt ? Date.parse(a.endedAt) : NaN;
			ended.push({ a, i, at: Number.isNaN(at) ? -Infinity : at });
		} else live.push(a);
	});
	ended.sort((x, y) => (y.at === x.at ? y.i - x.i : y.at - x.at));
	const sorted = ended.map((e) => e.a);
	return { live, recent: sorted.slice(0, RECENT_ENDED), older: sorted.slice(RECENT_ENDED) };
}
