/**
 * What the service worker does with each request: web-base-ui's policy,
 * given huddle's API paths. API paths are never answered from, or written to,
 * the cache (see @andrewmyhre/web-base-ui/sw-policy).
 *
 * This file stays because the Go test TestReservedSlugsCoverTheTopLevelPaths
 * reads API_PREFIXES from it, so a top-level path the API owns cannot become
 * a slug.
 */
import {
	API_PREFIXES as BASE_API_PREFIXES,
	isApiPath as isBaseApiPath,
	strategyFor as baseStrategyFor,
	type RequestLike,
	type Strategy
} from '@andrewmyhre/web-base-ui/sw-policy';

export type { RequestLike, Strategy };

/**
 * Every prefix the policy bypasses: the JSON API under /api, the Google
 * sign-in redirects under /auth, the probe, the project file links under /files (IMM-2447: a pasted link must reach the API, not the app shell), the sandboxed file view under /view (IMM-2685: same reason, and its pages must never be cached), and the package's own base
 * prefixes (/me, /openapi.json). Written out in full because the Go reserved
 * slug test parses this literal; sw-policy.test.ts asserts it covers the
 * package's list, so a release that widens that list fails here. Passed to
 * the package as its extra prefixes: without '/api' a cached /api/v1/me would
 * show a signed-out browser someone else's name.
 */
export const API_PREFIXES = ['/api', '/auth', '/health', '/files', '/view', '/me', '/openapi.json'] as const;

/** The package's own base prefixes, for the test that pins API_PREFIXES against them. */
export const PACKAGE_API_PREFIXES: readonly string[] = BASE_API_PREFIXES;

/** True for a path the API owns: a prefix itself, or below it as a segment. */
export function isApiPath(pathname: string): boolean {
	return isBaseApiPath(pathname, [...API_PREFIXES]);
}

export function strategyFor(req: RequestLike, origin: string, precached: ReadonlySet<string>): Strategy {
	return baseStrategyFor(req, origin, precached, [...API_PREFIXES]);
}
