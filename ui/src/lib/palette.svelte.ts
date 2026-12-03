import { patchMySettings, type PatchUserSettingsInput } from '$lib/api';
import { loadMySettings } from '$lib/mySettings';
import { applyPalette, cachePalette, isPalette, readCachedPalette, type PaletteId } from '$lib/palette';

/**
 * The signed-in user's palette (IMM-2802), the same shape as themeStore (theme.svelte.ts, IMM-2710): `current` starts
 * from the cache the inline script in app.html already applied, `load` replaces it with the server's value (the
 * truth), and `set` applies a choice at once and saves it, putting the old value back if the save fails.
 */
class PaletteStore {
	current: PaletteId = $state('soft');
	/** Saves in flight. */
	pending = $state(0);
	/** The last value the server confirmed (a load or a save answer), which a failed save falls back to. */
	private confirmed: PaletteId;
	/** Counts `set` calls: only the latest may revert or re-apply, so an older save settling late cannot undo a newer choice. */
	private seq = 0;

	constructor() {
		this.current = readCachedPalette();
		this.confirmed = this.current;
	}

	get saving(): boolean {
		return this.pending > 0;
	}

	private apply(id: PaletteId): void {
		this.current = id;
		applyPalette(id);
		cachePalette(id);
	}

	/** Apply the cached palette's fonts (the script in app.html set the attribute but cannot load fonts), then read the server's. */
	async load(): Promise<void> {
		const mine = this.seq;
		applyPalette(this.current);
		try {
			const s = await loadMySettings();
			// A choice made while this was loading is newer than what it read: the read says nothing about it, so it
			// neither replaces the choice nor becomes the value a failed save falls back to.
			if (!isPalette(s.palette) || mine !== this.seq) return;
			this.confirmed = s.palette;
			this.apply(s.palette);
		} catch {
			// Keep the cached palette: the settings could not be read.
		}
	}

	/**
	 * Apply `id` now and save it. If the save of the LATEST call fails, the last server-confirmed palette goes back
	 * and the error is thrown. A call that a newer one has replaced settles quietly.
	 */
	async set(id: PaletteId): Promise<void> {
		const mine = ++this.seq;
		this.apply(id);
		this.pending++;
		try {
			const s = await patchMySettings(undefined, { palette: id as PatchUserSettingsInput['palette'] });
			if (isPalette(s.palette)) {
				this.confirmed = s.palette;
				if (mine === this.seq && s.palette !== id) this.apply(s.palette);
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

export const paletteStore = new PaletteStore();
