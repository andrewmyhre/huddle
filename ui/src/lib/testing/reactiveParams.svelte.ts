/**
 * Route parameters as reactive state, for a test that mocks `$app/state` with a plain object (IMM-3214): set the
 * mocked page's `params` to this before rendering, and a later change (another workflow id) re-runs what reads them.
 */
export function reactiveParams<T extends Record<string, string | undefined>>(initial: T): T {
	const params = $state(initial);
	return params;
}
