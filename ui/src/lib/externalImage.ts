import { imageProxyUrl } from '$lib/api';

/**
 * Tap to load an external image (IMM-2933). The renderer (markdown.ts) leaves a "Load image from <host>" button where
 * an agent wrote `![x](https://host/...)`; nothing is fetched until it is tapped, because the address itself can carry
 * a secret and any fetch, by the browser or by Huddle, sends it. A tap asks the Huddle image proxy for the image
 * (GET .../image-proxy, which refuses internal addresses, caps the size and checks the bytes), and the answer is drawn
 * in place of the button. A failure is shown beside the button, which becomes Retry.
 *
 * The text is rendered as HTML by the stream, so this works on the DOM it left: one delegated click handler for the
 * whole stream, and the loaded pictures' object URLs are released with `dispose`.
 */

/** What a failed fetch says, by the proxy's status. */
export function loadErrorText(status: number, host: string): string {
	switch (status) {
		case 413:
			return 'That image is over 5 MiB.';
		case 415:
			return 'That is not a PNG, JPEG, GIF, WebP or AVIF image.';
		case 429:
			return 'Too many images loaded just now. Try again shortly.';
		case 504:
			return `${host} took too long to answer.`;
		case 401:
		case 403:
		case 404:
			return 'This image cannot be loaded here.';
		default:
			return `Could not load the image from ${host}.`;
	}
}

export type ExternalImageLoader = {
	/** The click handler of a stream's text: returns whether the click was a Load image button's. */
	click: (target: EventTarget | null) => boolean;
	/** Releases every picture loaded so far. */
	dispose: () => void;
};

export function createExternalImageLoader(opts: {
	projectID: () => string | undefined;
	sessionID: () => string | undefined;
	fetch?: typeof globalThis.fetch;
}): ExternalImageLoader {
	const urls = new Set<string>();

	async function load(button: HTMLButtonElement): Promise<void> {
		const projectID = opts.projectID();
		const sessionID = opts.sessionID();
		const target = button.getAttribute('data-ext-image') ?? '';
		const host = button.getAttribute('data-ext-host') ?? '';
		const alt = button.getAttribute('data-ext-alt') ?? '';
		const wrap = button.closest('.ext-image');
		wrap?.querySelector('.ext-image-error')?.remove();
		if (!projectID || !sessionID || target === '') return;
		const idle = `Load image from ${host}`;
		button.disabled = true;
		button.textContent = 'Loading…';
		const fail = (status: number) => {
			button.disabled = false;
			button.textContent = 'Retry';
			const note = button.ownerDocument.createElement('span');
			note.className = 'ext-image-error';
			note.setAttribute('role', 'alert');
			note.textContent = loadErrorText(status, host);
			button.after(note);
		};
		try {
			const res = await (opts.fetch ?? globalThis.fetch)(imageProxyUrl(projectID, sessionID, target), { credentials: 'same-origin', referrerPolicy: 'no-referrer' });
			if (!res.ok) return fail(res.status);
			const blob = await res.blob();
			if (!button.isConnected) return;
			const src = URL.createObjectURL(blob);
			urls.add(src);
			const img = button.ownerDocument.createElement('img');
			img.src = src;
			img.alt = alt;
			img.loading = 'lazy';
			img.decoding = 'async';
			img.referrerPolicy = 'no-referrer';
			img.tabIndex = 0;
			// The stream's tap-to-zoom takes an image that carries the original.
			img.setAttribute('data-full', src);
			img.onerror = () => {
				img.replaceWith(button);
				button.textContent = idle;
				fail(0);
			};
			button.replaceWith(img);
		} catch {
			fail(0);
		}
	}

	return {
		click(target) {
			const button = target instanceof Element ? target.closest('button[data-ext-image]') : null;
			if (!(button instanceof HTMLButtonElement) || button.disabled) return false;
			void load(button);
			return true;
		},
		dispose() {
			for (const u of urls) URL.revokeObjectURL(u);
			urls.clear();
		}
	};
}
