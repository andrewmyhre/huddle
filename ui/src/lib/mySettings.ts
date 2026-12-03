import { getMySettings, type UserSettings } from '$lib/api';

let inflight: Promise<UserSettings> | undefined;

/**
 * The signed-in user's settings, read once for everyone who asks while a read is in flight. The theme store (IMM-2710)
 * and the palette store (IMM-2802) both load from the layout on mount; this makes that one GET /me/settings, not two.
 * Nothing is cached after the read settles, so the next load (another page, a later visit) reads again.
 */
export function loadMySettings(): Promise<UserSettings> {
	if (!inflight) {
		inflight = getMySettings().finally(() => {
			inflight = undefined;
		});
	}
	return inflight;
}
