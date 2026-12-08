/**
 * What the open session shares with the page's top row on a phone (IMM-3104). The agent switcher and the people menu
 * sit in the page's bar, but the agents, their tabs and the agent tree belong to the thread; the thread registers this
 * here while it is mounted and the bar reads it. Wider than a phone nothing reads it.
 */
/** endedAt is when an ended sub-agent ended (IMM-3115), for the switcher's order; absent while it runs. */
export type ChromeAgent = { id: string; label: string; status: string; endedAt?: string };

export type Chrome = {
	/** The stream showing: an agent's id, or null for Main. */
	active: string | null;
	/** What the switcher says: Main, or the showing agent's name. */
	activeLabel: string;
	/** The session's sub-agents, for the switcher and the people menu. */
	agents: ChromeAgent[];
	/** The background agents running (the badge on the name). */
	running: number;
	/** The agents the live tree counts as running (the second number on the people control). */
	liveAgents: number;
	select: (id: string | null) => void;
	/** Opens the agent tree dialog; gets the control, which takes focus back on close. */
	showAgents: (opener: HTMLElement) => void;
};

class SessionChrome {
	current: Chrome | null = $state.raw(null);
	private owner = 0;

	register(chrome: Chrome): () => void {
		const id = ++this.owner;
		this.current = chrome;
		return () => {
			if (this.owner === id) this.current = null;
		};
	}
}

export const sessionChrome = new SessionChrome();
