import { describe, expect, it, vi } from 'vitest';
import { createExternalImageLoader, loadErrorText } from './externalImage';
import { externalImage } from './streamImages';
import { renderMarkdown } from './markdown';

// IMM-2933.

describe('externalImage (what may be offered)', () => {
	it('takes an absolute https address and names its full host', () => {
		expect(externalImage('https://img.example.com/a.png?q=1')).toEqual({ url: 'https://img.example.com/a.png?q=1', host: 'img.example.com' });
		expect(externalImage('https://img.example.com:8443/a.png')?.host).toBe('img.example.com:8443');
		// A look-alike host is shown as the name the browser really resolves.
		expect(externalImage('https://аpple.example/a.png')?.host).toBe('xn--pple-43d.example');
	});

	it.each([
		['http://img.example.com/a.png'],
		['//img.example.com/a.png'],
		['/a.png'],
		['ftp://img.example.com/a.png'],
		['javascript:alert(1)'],
		['data:image/png;base64,AAAA'],
		['https://user:pw@img.example.com/a.png'],
		['https://user@img.example.com/a.png'],
		['https:///a.png'],
		['https://img.example.com/a b.png'],
		['https://img.example.com\\@evil.example/a.png'],
		[`https://img.example.com/${'a'.repeat(2100)}`]
	])('refuses %s', (href) => {
		expect(externalImage(href)).toBeUndefined();
	});
});

describe('renderMarkdown external image button', () => {
	const html = (md: string, projectID?: string) => {
		const d = document.createElement('div');
		d.innerHTML = renderMarkdown(md, { projectID });
		return d;
	};

	it('puts a button beside the link when the stream has a project', () => {
		const d = html('![a "cat"](https://img.example.com/c.png)', 'p-1');
		const b = d.querySelector('button')!;
		expect(b.getAttribute('data-ext-image')).toBe('https://img.example.com/c.png');
		expect(b.getAttribute('data-ext-alt')).toBe('a "cat"');
		expect(b.textContent).toBe('Load image from img.example.com');
		const a = d.querySelector('a')!;
		expect(a.getAttribute('href')).toBe('https://img.example.com/c.png');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
		expect(a.getAttribute('target')).toBe('_blank');
		expect(d.querySelector('img')).toBeNull();
	});

	it('is a plain link without a project, for http, and for an address with credentials', () => {
		for (const [md, project] of [
			['![x](https://img.example.com/c.png)', undefined],
			['![x](http://img.example.com/c.png)', 'p-1'],
			['![x](https://u:p@img.example.com/c.png)', 'p-1']
		] as const) {
			const d = html(md, project);
			expect(d.querySelector('button')).toBeNull();
			expect(d.querySelector('a')).not.toBeNull();
		}
	});

	it('cannot be forged by model text: a raw button is dropped', () => {
		const d = html('<button data-ext-image="https://evil.example/x">Load</button> <span class="ext-image">x</span>', 'p-1');
		expect(d.querySelector('button')).toBeNull();
		expect(d.querySelector('[data-ext-image]')).toBeNull();
	});

	it('stops offering after the per-message cap', () => {
		const md = Array.from({ length: 25 }, (_, i) => `![x](https://img.example.com/${i}.png)`).join('\n\n');
		const d = html(md, 'p-1');
		expect(d.querySelectorAll('button')).toHaveLength(20);
		expect(d.querySelectorAll('a')).toHaveLength(25);
	});
});

describe('createExternalImageLoader', () => {
	function setup(fetchImpl: typeof fetch, ids: { project?: string; session?: string } = { project: 'p', session: 's' }) {
		const root = document.createElement('div');
		root.innerHTML =
			'<span class="ext-image"><a href="https://h.example/x.png">x</a> <button type="button" data-ext-image="https://h.example/x.png?a=b&c=d" data-ext-alt="alt" data-ext-host="h.example">Load image from h.example</button></span>';
		document.body.append(root);
		const loader = createExternalImageLoader({ projectID: () => ids.project, sessionID: () => ids.session, fetch: fetchImpl });
		return { root, loader, button: root.querySelector('button')! };
	}

	it('sends the address encoded, with same-origin credentials and no referrer', async () => {
		URL.createObjectURL = vi.fn(() => 'blob:x');
		const f = vi.fn().mockResolvedValue(new Response(new Blob(['x'])));
		const { loader, button } = setup(f);
		expect(loader.click(button)).toBe(true);
		await vi.waitFor(() => expect(f).toHaveBeenCalled());
		expect(f.mock.calls[0][0]).toBe('/api/v1/projects/p/image-proxy?session_id=s&url=https%3A%2F%2Fh.example%2Fx.png%3Fa%3Db%26c%3Dd');
		expect(f.mock.calls[0][1]).toMatchObject({ credentials: 'same-origin', referrerPolicy: 'no-referrer' });
	});

	it('ignores a click that is not on a Load image button, and a disabled one', () => {
		const f = vi.fn();
		const { loader, root, button } = setup(f);
		expect(loader.click(root.querySelector('a'))).toBe(false);
		expect(loader.click(null)).toBe(false);
		button.disabled = true;
		expect(loader.click(button)).toBe(false);
		expect(f).not.toHaveBeenCalled();
	});

	it('does not double load while a fetch is in flight', async () => {
		let release: (r: Response) => void = () => {};
		const f = vi.fn().mockReturnValue(new Promise<Response>((r) => (release = r)));
		const { loader, button } = setup(f);
		loader.click(button);
		expect(button.textContent).toBe('Loading…');
		expect(loader.click(button)).toBe(false);
		release(new Response('', { status: 500 }));
		await vi.waitFor(() => expect(button.textContent).toBe('Retry'));
		expect(f).toHaveBeenCalledTimes(1);
	});

	it('says a network failure inline and offers Retry', async () => {
		const f = vi.fn().mockRejectedValue(new TypeError('offline'));
		const { loader, button, root } = setup(f);
		loader.click(button);
		await vi.waitFor(() => expect(root.querySelector('.ext-image-error')?.textContent).toBe('Could not load the image from h.example.'));
		expect(button.textContent).toBe('Retry');
		expect(root.querySelector('.ext-image-error')?.getAttribute('role')).toBe('alert');
	});

	it('goes back to a Retry when the picture itself does not decode', async () => {
		URL.createObjectURL = vi.fn(() => 'blob:bad');
		const f = vi.fn().mockResolvedValue(new Response(new Blob(['not an image'])));
		const { loader, button, root } = setup(f);
		loader.click(button);
		await vi.waitFor(() => expect(root.querySelector('img')).not.toBeNull());
		root.querySelector('img')!.dispatchEvent(new Event('error'));
		expect(root.querySelector('img')).toBeNull();
		expect(root.querySelector('button')?.textContent).toBe('Retry');
		expect(root.querySelector('.ext-image-error')).not.toBeNull();
	});

	it('does nothing when the stream has no project or session', () => {
		const f = vi.fn();
		const { loader, button } = setup(f, {});
		loader.click(button);
		expect(f).not.toHaveBeenCalled();
		expect(button.disabled).toBe(false);
	});
});

describe('loadErrorText', () => {
	it.each([
		[413, 'over 5 MiB'],
		[415, 'not a PNG'],
		[429, 'Too many'],
		[504, 'h.example took too long'],
		[404, 'cannot be loaded here'],
		[502, 'Could not load the image from h.example']
	])('%i reads %s', (status, text) => {
		expect(loadErrorText(status, 'h.example')).toContain(text);
	});
});
