import { listUsers, MAX_SUBJECT_LENGTH, MAX_USER_LOOKUP, type DirectoryUser } from '$lib/api';

/**
 * The UI's side of the user directory (IMM-2202, docs/users.md): who a
 * created_by, an answerer or a role binding's subject is. Every response
 * carries the bare OIDC subject; this resolves subjects through GET
 * /api/v1/users, once each, and keeps the answer for the page's life, so
 * a page that polls (Activity) does not ask again on every poll.
 *
 * Shown as: "you" for the signed-in user where a component asks for it, a
 * token:<name> as it is (a token is not a person), the name for a subject
 * that has signed in, and the raw subject otherwise (never signed in, the
 * lookup failed, or not answered yet). The email is only what the API gave,
 * which is only for an admin in scope; it goes in a tooltip.
 */

/** A failed lookup is not retried for this long, so a poll does not hammer a failing route. */
export const RETRY_MS = 30_000;

/** A subject whose lookup failed is asked once more this long after the failure (IMM-2568). */
export const RETRY_ONCE_MS = 5_000;

type Lookup = (subjects: string[]) => Promise<DirectoryUser[]>;

export class UserDirectory {
	// subject -> the user, or null once asked and not found.
	#known: Map<string, DirectoryUser | null> = $state(new Map());
	#queued = new Set<string>();
	#asking = new Set<string>();
	#scheduled = false;
	#failedAt = 0;
	// Subjects whose lookup failed and are due one retry, and those already retried once.
	#retryDue = new Set<string>();
	#retried = new Set<string>();
	#retryTimer: ReturnType<typeof setTimeout> | undefined;
	#lookup: Lookup;
	#now: () => number;

	constructor(lookup: Lookup = (s) => listUsers(undefined, s), now: () => number = Date.now) {
		this.#lookup = lookup;
		this.#now = now;
	}

	/**
	 * Ask for subjects not resolved yet, in one batch per tick (split at the
	 * route's limit). A token:<name>, the empty string and a subject longer
	 * than the route takes (which would fail its whole batch) are never asked.
	 */
	want(subjects: Iterable<string>): void {
		for (const s of subjects) {
			if (!s || isToken(s) || tooLong(s) || this.#known.has(s) || this.#asking.has(s)) continue;
			this.#queued.add(s);
		}
		if (this.#queued.size === 0 || this.#scheduled) return;
		if (this.#failedAt && this.#now() - this.#failedAt < RETRY_MS) return;
		this.#scheduled = true;
		queueMicrotask(() => void this.#flush());
	}

	async #flush(): Promise<void> {
		this.#scheduled = false;
		const all = [...this.#queued];
		this.#queued.clear();
		for (const s of all) this.#asking.add(s);
		for (let i = 0; i < all.length; i += MAX_USER_LOOKUP) {
			const batch = all.slice(i, i + MAX_USER_LOOKUP);
			try {
				const users = await this.#lookup(batch);
				const next = new Map(this.#known);
				const found = new Map(users.map((u) => [u.subject, u]));
				for (const s of batch) next.set(s, found.get(s) ?? null);
				this.#known = next;
			} catch {
				// Shown raw for now. Each subject gets one retry RETRY_ONCE_MS later; after that, asked again on a later want() once RETRY_MS has passed.
				this.#failedAt = this.#now();
				for (const s of batch) {
					if (this.#retried.has(s)) continue;
					this.#retried.add(s);
					this.#retryDue.add(s);
				}
				this.#armRetry();
			} finally {
				for (const s of batch) this.#asking.delete(s);
			}
		}
	}

	/** One timer for the subjects due a retry; it bypasses the RETRY_MS gate, since it is the one retry. */
	#armRetry(): void {
		if (this.#retryDue.size === 0 || this.#retryTimer !== undefined) return;
		this.#retryTimer = setTimeout(() => {
			this.#retryTimer = undefined;
			for (const s of this.#retryDue) if (!this.#known.has(s)) this.#queued.add(s);
			this.#retryDue.clear();
			if (this.#queued.size === 0 || this.#scheduled) return;
			this.#scheduled = true;
			queueMicrotask(() => void this.#flush());
		}, RETRY_ONCE_MS);
	}

	/** Forget everything, as a fresh page load does (tests). */
	clear(): void {
		this.#known = new Map();
		this.#queued.clear();
		this.#failedAt = 0;
		this.#retryDue.clear();
		this.#retried.clear();
		if (this.#retryTimer !== undefined) clearTimeout(this.#retryTimer);
		this.#retryTimer = undefined;
	}

	/** The person behind a subject, if the directory has answered for them. */
	user(subject: string): DirectoryUser | undefined {
		return this.#known.get(subject) ?? undefined;
	}

	/**
	 * What to show for a subject: "you" (when meID is given and matches), a token as is, the name, else the subject.
	 * Lowercase because it sits mid-sentence ("by you"); author() is the standalone label, so it says "You".
	 */
	label(subject: string, meID?: string): string {
		if (meID && subject === meID) return 'you';
		return this.user(subject)?.name.trim() || subject;
	}

	/**
	 * Who sent a message (IMM-2568, IMM-1995): the viewer's own name with
	 * "(you)" after it, or "You" when their name is not known yet; a token as
	 * is; else the name, else the email's local part (the API gives an email
	 * only to an admin in scope), else "Someone" for a subject the directory
	 * does not know. A raw id is never shown here.
	 */
	author(subject: string, meID?: string): string {
		if (meID && subject === meID) {
			const mine = this.user(subject)?.name.trim();
			return mine ? `${mine} (you)` : 'You';
		}
		if (isToken(subject)) return subject;
		const u = this.user(subject);
		const name = u?.name.trim();
		if (name) return name;
		const local = u?.email?.split('@')[0]?.trim();
		return local || 'Someone';
	}

	/**
	 * The tooltip for a subject: the email where the API gave one, and the
	 * subject itself when a name is shown, so the id is still at hand.
	 */
	title(subject: string): string | undefined {
		const u = this.user(subject);
		if (!u) return undefined;
		const parts = [u.email, u.name.trim() ? subject : ''].filter(Boolean);
		return parts.length ? parts.join(' · ') : undefined;
	}
}

/**
 * A subject the route would refuse (422), which would fail its whole batch;
 * counted in characters (code points), as the server counts.
 */
function tooLong(subject: string): boolean {
	return [...subject].length > MAX_SUBJECT_LENGTH;
}

/** Whether a subject is a project token's created_by (token:<name>), never a person. */
export function isToken(subject: string): boolean {
	return subject.startsWith('token:');
}

/** The app's one directory: a subject resolved on one page is known on the next. */
export const userDirectory = new UserDirectory();
