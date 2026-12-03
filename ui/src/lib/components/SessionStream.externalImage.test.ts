import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn().mockResolvedValue([]) }));

// IMM-2933: an external image loads only on a tap, through the Huddle image proxy.

const ev = (seq: number, text: string): LabEvent =>
	({ seq, kind: 'message', received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', message: { text } } } }) as unknown as LabEvent;
const entries = (text: string) => sessionStream([], [ev(1, text)], false);
const pf = { projectID: 'p-1', slug: 'research', sessionID: 's-1' };
const PROXY = (u: string) => `/api/v1/projects/p-1/image-proxy?session_id=s-1&url=${encodeURIComponent(u)}`;

let fetchMock: ReturnType<typeof vi.fn>;
beforeEach(() => {
	fetchMock = vi.fn();
	vi.stubGlobal('fetch', fetchMock);
	URL.createObjectURL = vi.fn(() => 'blob:http://localhost/loaded');
	URL.revokeObjectURL = vi.fn();
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

const ok = () => new Response(new Blob(['x'], { type: 'image/png' }), { status: 200 });

describe('SessionStream external images (IMM-2933)', () => {
	it('offers a button naming the full host and loads nothing without a tap', async () => {
		const { container } = render(SessionStream, { entries: entries('![cat](https://img.example.com:8443/c.png?q=1)'), projectFiles: pf });
		const button = container.querySelector<HTMLButtonElement>('.prose button[data-ext-image]')!;
		expect(button.textContent).toBe('Load image from img.example.com:8443');
		expect(container.querySelector('.prose img')).toBeNull();
		// The link to the original stays, as before IMM-2933.
		expect(container.querySelector('.prose a')?.getAttribute('href')).toBe('https://img.example.com:8443/c.png?q=1');
		await new Promise((r) => setTimeout(r, 20));
		expect(fetchMock).not.toHaveBeenCalled();
		expect(document.querySelector('img[src^="https://"]')).toBeNull();
	});

	it('a tap fetches through the proxy, once, and draws the image in place of the button', async () => {
		fetchMock.mockResolvedValue(ok());
		const { container } = render(SessionStream, { entries: entries('![cat](https://img.example.com/c.png)'), projectFiles: pf });
		await fireEvent.click(container.querySelector('.prose button[data-ext-image]')!);
		await waitFor(() => expect(container.querySelector('.prose img')).not.toBeNull());
		expect(fetchMock).toHaveBeenCalledTimes(1);
		expect(fetchMock.mock.calls[0][0]).toBe(PROXY('https://img.example.com/c.png'));
		const img = container.querySelector('.prose img')!;
		expect(img.getAttribute('src')).toBe('blob:http://localhost/loaded');
		expect(img.getAttribute('alt')).toBe('cat');
		expect(container.querySelector('.prose button[data-ext-image]')).toBeNull();
		// The picture opens full size on a tap, like a project image.
		await fireEvent.click(img);
		expect(document.querySelectorAll('img[src="blob:http://localhost/loaded"]').length).toBe(2);
	});

	it('shows a failure inline with Retry, and a retry loads it', async () => {
		fetchMock.mockResolvedValueOnce(new Response('{}', { status: 415 })).mockResolvedValueOnce(ok());
		const { container } = render(SessionStream, { entries: entries('![cat](https://img.example.com/c.png)'), projectFiles: pf });
		await fireEvent.click(container.querySelector('.prose button[data-ext-image]')!);
		await waitFor(() => expect(container.querySelector('.ext-image-error')).not.toBeNull());
		expect(container.querySelector('.ext-image-error')?.textContent).toContain('not a PNG');
		const retry = container.querySelector<HTMLButtonElement>('.prose button[data-ext-image]')!;
		expect(retry.textContent).toBe('Retry');
		expect(retry.disabled).toBe(false);
		await fireEvent.click(retry);
		await waitFor(() => expect(container.querySelector('.prose img')).not.toBeNull());
		expect(container.querySelector('.ext-image-error')).toBeNull();
		expect(fetchMock).toHaveBeenCalledTimes(2);
	});

	it('draws no button without a project and fetches nothing when clicked', async () => {
		const { container } = render(SessionStream, { entries: entries('![cat](https://img.example.com/c.png)') });
		expect(container.querySelector('button[data-ext-image]')).toBeNull();
		expect(container.querySelector('.prose a')?.getAttribute('href')).toBe('https://img.example.com/c.png');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('never loads without the open session: the tap does nothing', async () => {
		const { container } = render(SessionStream, { entries: entries('![cat](https://img.example.com/c.png)'), projectFiles: { projectID: 'p-1', slug: 'r' } });
		await fireEvent.click(container.querySelector('.prose button[data-ext-image]')!);
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('releases the loaded pictures when the stream goes away', async () => {
		fetchMock.mockResolvedValue(ok());
		const { container, unmount } = render(SessionStream, { entries: entries('![cat](https://img.example.com/c.png)'), projectFiles: pf });
		await fireEvent.click(container.querySelector('.prose button[data-ext-image]')!);
		await waitFor(() => expect(container.querySelector('.prose img')).not.toBeNull());
		unmount();
		expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:http://localhost/loaded');
	});
});
