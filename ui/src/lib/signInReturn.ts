/**
 * Where to go back to after signing in. Sign-in is a server redirect that always lands on `/` (the server ignores a
 * return_to), so a page that sends a signed-out visitor to sign in keeps its address in this tab's sessionStorage,
 * and the home page goes there once it sees the user signed in. Only a path of this app counts: never another origin.
 * An entry is for the sign-in it was made for: it lasts RETURN_TTL_MS, and the first signed-in read takes it either way.
 */

const KEY = 'huddle.signInReturn';
/** Long enough for a Google sign-in, short enough that an abandoned one does not steer a later visit. */
export const RETURN_TTL_MS = 15 * 60 * 1000;

/** A path of this app: starts with one `/`, not `//` or `/\` (which a browser reads as another host). */
function isLocalPath(path: unknown): path is string {
	return typeof path === 'string' && path.startsWith('/') && !path.startsWith('//') && !path.startsWith('/\\');
}

/** Remember `path` (with its search) to return to after signing in. */
export function rememberSignInReturn(path: string, now = Date.now()): void {
	if (!isLocalPath(path)) return;
	try {
		sessionStorage.setItem(KEY, JSON.stringify({ path, at: now }));
	} catch {
		// A blocked store: the visitor lands on the home page, as before.
	}
}

/**
 * The remembered path, once: it is forgotten as it is read. Null when there is none, it has expired, or it is not a
 * path of this app.
 */
export function takeSignInReturn(now = Date.now()): string | null {
	try {
		const raw = sessionStorage.getItem(KEY);
		sessionStorage.removeItem(KEY);
		if (raw === null) return null;
		const { path, at } = JSON.parse(raw) as { path?: unknown; at?: unknown };
		if (typeof at !== 'number' || now - at < 0 || now - at > RETURN_TTL_MS) return null;
		return isLocalPath(path) ? path : null;
	} catch {
		return null;
	}
}
