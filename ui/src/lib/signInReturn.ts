/**
 * Where to go back to after signing in. Sign-in is a server redirect whose landing page is fixed (the server ignores
 * a return_to), so a page that sends a signed-out visitor to sign in keeps its address in this tab's sessionStorage,
 * and the home page goes there once it sees the user signed in. Only a path of this app counts: never another origin.
 */

const KEY = 'huddle.signInReturn';

/** A path of this app: starts with one `/`, not `//` or `/\` (which a browser reads as another host). */
function isLocalPath(path: string): boolean {
	return path.startsWith('/') && !path.startsWith('//') && !path.startsWith('/\\');
}

/** Remember `path` (with its search) to return to after signing in. */
export function rememberSignInReturn(path: string): void {
	if (!isLocalPath(path)) return;
	try {
		sessionStorage.setItem(KEY, path);
	} catch {
		// A blocked store: the visitor lands on the home page, as before.
	}
}

/** The remembered path, once: it is forgotten as it is read. Null when there is none or it is not a path of this app. */
export function takeSignInReturn(): string | null {
	try {
		const path = sessionStorage.getItem(KEY);
		sessionStorage.removeItem(KEY);
		return path !== null && isLocalPath(path) ? path : null;
	} catch {
		return null;
	}
}
