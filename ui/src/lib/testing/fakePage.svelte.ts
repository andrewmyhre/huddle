/**
 * A stand-in for `$app/state`'s page and `$app/navigation`'s goto in
 * component tests, with a reactive URL: goto pushes onto a fake history,
 * and back and forward move through it as the browser's buttons would, so a
 * page that follows page.url can be tested for both.
 */
export function createFakePage(start = 'https://huddle.test/') {
	let url = $state(new URL(start));
	const history: string[] = [url.href];
	let at = 0;
	const page = {
		get url() {
			return url;
		},
		/** No route parameters; a page that reads one mocks `$app/state` itself, deriving it from the URL. */
		params: {} as Record<string, string | undefined>
	};
	const go = (href: string) => {
		url = new URL(href);
	};
	return {
		page,
		/** goto: a push, or a replace with replaceState. Relative to the current URL. */
		async goto(to: string, opts: { replaceState?: boolean } = {}) {
			const href = new URL(to, url).href;
			if (opts.replaceState) history[at] = href;
			else {
				history.splice(at + 1);
				history.push(href);
				at++;
			}
			go(href);
		},
		back() {
			if (at > 0) go(history[--at]);
		},
		forward() {
			if (at < history.length - 1) go(history[++at]);
		},
		/** Open a URL fresh, as a pasted link does: the history starts there. */
		reset(href: string) {
			history.splice(0, history.length, new URL(href, url).href);
			at = 0;
			go(history[0]);
		},
		get href() {
			return url.href;
		}
	};
}

/** One shared fake, for vi.mock factories: both mocks import this module and get the same page. */
export const fakeRoute = createFakePage('https://huddle.test/activity');
