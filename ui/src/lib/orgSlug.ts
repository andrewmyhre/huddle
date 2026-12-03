/**
 * Organization slugs, as the server checks them (IMM-2249): the pattern and
 * length of `POST /api/v1/orgs`' `slug` field (server/organizations.go),
 * which is the organizations table's CHECK. The two server-only refusals, a
 * reserved slug and one shaped like an id, are 422s the form shows as they
 * come, because the list of reserved paths belongs to the server.
 */

export const SLUG_MAX = 40;
export const SLUG_PATTERN = /^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$/;

/** Why a slug is not acceptable, or null when it is. */
export function slugProblem(slug: string): string | null {
	if (slug === '') return 'Enter a slug.';
	if (slug.length > SLUG_MAX) return `Use at most ${SLUG_MAX} characters.`;
	if (!/^[a-z]/.test(slug)) return 'Start with a lowercase letter.';
	if (slug.endsWith('-')) return 'Do not end with a hyphen.';
	if (!SLUG_PATTERN.test(slug)) return 'Use only lowercase letters, digits and hyphens.';
	return null;
}

/** A slug suggested from a name: lowercase words joined by hyphens, starting with a letter, at most 40 characters. */
export function slugFromName(name: string): string {
	return name
		.toLowerCase()
		.normalize('NFKD')
		.replace(/[^a-z0-9]+/g, '-')
		.replace(/^[^a-z]+/, '')
		.slice(0, SLUG_MAX)
		.replace(/-+$/, '');
}
