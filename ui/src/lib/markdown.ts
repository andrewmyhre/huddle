import { Marked } from 'marked';
import DOMPurify from 'dompurify';
import { isApiPath } from '$lib/sw-policy';
import { MAX_IMAGES_PER_MESSAGE, externalImage, resolveImageSource } from '$lib/streamImages';

/**
 * Model and user text as safe HTML (IMM-2400). The text is markdown, parsed
 * with marked and then ALWAYS passed through DOMPurify: no raw HTML from the
 * model reaches the DOM unsanitised. External links open in a new tab with
 * rel="noopener noreferrer"; a link to this app's own origin (a relative path such
 * as a project file link, `/projects/<slug>?tab=files&file=...`, IMM-2779) opens in
 * place, so the router takes it and the reader keeps one tab. DOMPurify drops
 * javascript: and other script URLs from href.
 */
const parser = new Marked({
	gfm: true,
	breaks: true,
	async: false,
	renderer: {
		// A remote image is a beacon: the browser fetches it the moment it
		// renders, so model text could leak data in the URL. An image is drawn
		// only from a source that cannot leak (IMM-2932, streamImages.ts); any
		// other is a plain link (alt text and address) the reader chooses to open.
		// The <img> is NOT put in the HTML here: the sanitiser below forbids every
		// img, so a model's own cannot survive. A marker stands in, and
		// `drawImages` swaps it for the vetted element after sanitising.
		image({ href, text }) {
			const src = resolveImageSource(href, running?.projectID);
			if (src.kind === 'refused') return escapeHTML(text || 'image');
			if (src.kind === 'link' || !running || running.images.length >= MAX_IMAGES_PER_MESSAGE) {
				const label = text ? `${text} (${href})` : href;
				const link = `<a href="${escapeHTML(href)}">${escapeHTML(label)}</a>`;
				// IMM-2933: an external https image is also offered a "Load image from <host>" button, which
				// fetches nothing until it is tapped (externalImage.ts). The link stays as the fallback.
				const ext = running?.projectID && running.images.length < MAX_IMAGES_PER_MESSAGE ? externalImage(href) : undefined;
				if (!running || !ext) return link;
				// The sanitiser never sees this element, so its link is given what the sanitiser's hook gives a link.
				const outside = link.replace('<a ', '<a target="_blank" rel="noopener noreferrer" ');
				running.images.push(`<span class="ext-image">${outside} <button type="button" class="load-ext-image" data-ext-image="${escapeHTML(ext.url)}" data-ext-alt="${escapeHTML(text)}" data-ext-host="${escapeHTML(ext.host)}">Load image from ${escapeHTML(ext.host)}</button></span>`);
				return `${MARK}${running.images.length - 1}x`;
			}
			const full = src.kind === 'file' ? ` data-full="${escapeHTML(src.full)}"` : '';
			running.images.push(`<img src="${escapeHTML(src.src)}" alt="${escapeHTML(text)}" loading="lazy" decoding="async" referrerpolicy="no-referrer" tabindex="0"${full}>`);
			return `${MARK}${running.images.length - 1}x`;
		}
	}
});

/** The render in progress (parse is synchronous): the project its files come from, and the vetted images so far. */
let running: { projectID?: string; images: string[] } | undefined;

/**
 * The stand-in for an image between parsing and sanitising. The random part is made per page load, so model text
 * cannot spell a marker; and a marker only ever becomes an element this module built, from an index it counted.
 */
const MARK = `HUDDLEIMG${Math.random().toString(36).slice(2, 10)}x`;

/** Puts the vetted images where their markers are. A marker with no image behind it (forged, or cut) is left as text. */
function drawImages(html: string, images: string[]): string {
	if (images.length === 0) return html;
	return html.replace(new RegExp(`${MARK}(\\d+)x`, 'g'), (m, n: string) => images[Number(n)] ?? m);
}

let hooked = false;

function hook(): void {
	if (hooked) return;
	hooked = true;
	DOMPurify.addHook('afterSanitizeAttributes', (node) => {
		if (node.tagName === 'A' && node.hasAttribute('href')) {
			if (sameOrigin(node.getAttribute('href') ?? '')) {
				node.removeAttribute('target');
				node.removeAttribute('rel');
				return;
			}
			node.setAttribute('target', '_blank');
			node.setAttribute('rel', 'noopener noreferrer');
		}
	});
}

/**
 * Whether a link points into this app: a relative path, or an absolute address on this page's origin. A
 * protocol-relative `//host/x` is another origin, and so is mailto: (its origin is opaque). A path the server owns
 * (`/files/<id>/x`, `/view/...`, `/api/...`, `/auth/...`, `isApiPath`) is not a page of the app: the router would call it
 * not found, so it keeps the new tab and a real request.
 */
function sameOrigin(href: string): boolean {
	const here = globalThis.location?.origin;
	if (!here || here === 'null') return false;
	try {
		const url = new URL(href, here);
		return url.origin === here && !isApiPath(url.pathname);
	} catch {
		return false;
	}
}

/** Escapes text for use as HTML, for when no DOM is there to sanitise with. */
export function escapeHTML(s: string): string {
	return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/** Sanitises HTML; the one call every rendered string passes through. */
export function sanitize(html: string): string {
	hook();
	const opts = {
		USE_PROFILES: { html: true },
		// No tag that fetches or embeds anything, and none that styles the page.
		FORBID_TAGS: ['style', 'form', 'input', 'button', 'img', 'picture', 'source', 'video', 'audio', 'iframe', 'object', 'embed', 'svg', 'math', 'noscript', 'template', 'link', 'meta', 'base', 'textarea', 'select', 'option', 'optgroup', 'track', 'frame', 'frameset', 'applet'],
		// No style, and no class or id the model could use to hijack the app's own styles.
		FORBID_ATTR: ['style', 'class', 'id', 'srcset', 'src', 'background'],
		// Links go to web addresses, mail or relative paths: no data: or script schemes.
		ALLOWED_URI_REGEXP: /^(?:(?:https?|mailto):|[^a-z]|[a-z+.-]+(?:[^a-z+.\-:]|$))/i
	};
	// Sanitise until the output stops changing. One pass is enough in a real browser (IMM-2934 ran the multi-element
	// corpus in Chromium: nothing survives). happy-dom's NodeIterator skips the node after a removed one, so each pass
	// can leave a sibling of a removed element untouched (a <video poster> after an <img>, a styled div, a <link>), and a
	// line of several such elements needs several passes. Run to a fixed point, which is also the proof the output is
	// clean: one more pass changes nothing. If it never settles, show the text as plain text rather than trust it. That
	// is NOT only a happy-dom matter: real Chromium never settles on a few hundred nested unclosed
	// <table><tr><td> (each pass re-parses and foster-parents), so such a message is shown escaped. The image markers are
	// dropped from that text, so no <img> is drawn inside an escaped message (renderMarkdown only swaps what it finds).
	let out = DOMPurify.sanitize(html, opts);
	for (let i = 0; ; i++) {
		const next = DOMPurify.sanitize(out, opts);
		if (next === out) return out;
		if (i >= MAX_SANITIZE_PASSES) return escapeHTML(html).split(MARK).join('');
		out = next;
	}
}

/** More passes than any input needs (each removes at least one element); past this the output is not trusted. */
export const MAX_SANITIZE_PASSES = 64;

/** Markdown to sanitised HTML. Without a DOM the text is shown escaped instead. */
export function renderMarkdown(text: string, opts: { projectID?: string } = {}): string {
	// The same text draws different images in another project, so the project is part of the key.
	const key = `${opts.projectID ?? ''}\u0000${text}`;
	const hit = cache.get(key);
	if (hit !== undefined) return hit;
	let out: string;
	if (DOMPurify.isSupported) {
		running = { projectID: opts.projectID, images: [] };
		try {
			const html = parser.parse(text) as string;
			out = drawImages(sanitize(html).trim(), running.images);
		} finally {
			running = undefined;
		}
	} else {
		out = `<p>${escapeHTML(text)}</p>`;
	}
	// Polls re-render unchanged text; remember it. Oldest entries go first.
	if (cache.size >= CACHE_MAX) cache.delete(cache.keys().next().value as string);
	cache.set(key, out);
	return out;
}

const CACHE_MAX = 500;
const cache = new Map<string, string>();

/** Test hook: counts and clears the memo. */
export function clearMarkdownCache(): number {
	const n = cache.size;
	cache.clear();
	return n;
}
