import { patchMySettings } from '$lib/api';
import { loadMySettings } from '$lib/mySettings';
import { applyTheme, cacheTheme, isTheme, readCachedTheme, type Theme } from '$lib/theme';

/**
 * The signed-in user's theme (IMM-2710). `current` starts from the cache the inline script in app.html already
 * applied, `load` replaces it with the server's value (the truth), and `set` applies a choice at once and saves it,
 * putting the old value back if the save fails. No reload anywhere.
 */
class ThemeStore {
	current: Theme = $state('system');
	/** Saves in flight: the settings page shows Saving until the latest one finishes. */
	pending = $state(0);
	/** The last value the server confirmed (a load or a save answer), which a failed save falls back to. */
	private confirmed: Theme;
	/** Counts `set` calls: only the latest may revert or re-apply, so an older save settling late cannot undo a newer choice. */
	private seq = 0;

	constructor() {
		this.current = readCachedTheme();
		this.confirmed = this.current;
	}

	get saving(): boolean {
		return this.pending > 0;
	}

	private apply(theme: Theme): void {
		this.current = theme;
		applyTheme(theme);
		cacheTheme(theme);
	}

	/** Read the server's value and apply it. A failure (signed out, offline) keeps what is applied. */
	async load(): Promise<void> {
		const mine = this.seq;
		try {
			const s = await loadMySettings();
			// A choice made while this was loading is newer than what it read: the read says nothing about it, so it
			// neither replaces the choice nor becomes the value a failed save falls back to.
			if (!isTheme(s.theme) || mine !== this.seq) return;
			this.confirmed = s.theme;
			this.apply(s.theme);
		} catch {
			// Keep the cached theme: the settings could not be read.
		}
	}

	/**
	 * Apply `theme` now and save it. If the save of the LATEST call fails, the last server-confirmed theme goes back
	 * and the error is thrown. A call that a newer one has replaced settles quietly: it neither reverts nor applies.
	 */
	async set(theme: Theme): Promise<void> {
		const mine = ++this.seq;
		this.apply(theme);
		this.pending++;
		try {
			const s = await patchMySettings(undefined, { theme });
			if (isTheme(s.theme)) {
				this.confirmed = s.theme;
				if (mine === this.seq && s.theme !== theme) this.apply(s.theme);
			}
		} catch (e) {
			if (mine === this.seq) {
				this.apply(this.confirmed);
				throw e;
			}
		} finally {
			this.pending--;
		}
	}
}

export const themeStore = new ThemeStore();
