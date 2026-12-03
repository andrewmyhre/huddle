import { ApiError } from '$lib/api';

/**
 * Two decisions the project and the personal MCP components make identically (IMM-2750), kept in one place so they
 * cannot drift apart.
 */

/** An address the browser may be sent to: https, no user name or password. */
export function isSecureAddress(raw: string): boolean {
	try {
		const u = new URL(raw);
		return u.protocol === 'https:' && u.username === '' && u.password === '';
	} catch {
		return false;
	}
}

/**
 * Whether a failed paste-back finish leaves the pasted address in the field. A plain 422 (a mistyped address, or no
 * state in it) does not burn the sign-in, so the value stays to be corrected. Any other answer, including the
 * provider's own refusal (code oauth_refused), has used or lost the single-use code: it is not kept.
 */
export function keepPastedAddress(e: unknown): boolean {
	if (!(e instanceof ApiError) || e.status !== 422) return false;
	return (e.problem as { code?: unknown } | undefined)?.code !== 'oauth_refused';
}
