/**
 * Whether the window is phone width (IMM-2233): the same 760px the Activity
 * mockups use for their phone layout. Without matchMedia (a test, a server
 * render) it reads false, so the desktop layout is the default.
 */
export const PHONE_QUERY = '(max-width: 760px)';

class Phone {
	current = $state(false);

	/** Start following the window; returns the stop function. Call from onMount. */
	watch(): () => void {
		if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {};
		const mql = window.matchMedia(PHONE_QUERY);
		this.current = mql.matches;
		const on = (e: { matches: boolean }) => (this.current = e.matches);
		mql.addEventListener('change', on);
		return () => mql.removeEventListener('change', on);
	}
}

export const phone = new Phone();
