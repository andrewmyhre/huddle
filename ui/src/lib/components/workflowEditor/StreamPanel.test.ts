import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { ApiError, getSession, listRequests, listSessionEvents, listSessionPage, type Session } from '$lib/api';
import StreamPanel, { STREAM_KEY_STEP, STREAM_MIN_W } from './StreamPanel.svelte';
import source from './StreamPanel.svelte?raw';

// IMM-3214: the agent stream popout. The session's reads are stubbed and EventSource is a fake, as the session
// controller's own tests do (sessionStream.test.ts); nothing reaches a server or a model.
vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionPage: vi.fn(),
		listRequests: vi.fn()
	};
});

const getMock = vi.mocked(getSession);

class FakeES {
	static all: FakeES[] = [];
	closed = false;
	constructor(public url: string) {
		FakeES.all.push(this);
	}
	addEventListener() {}
	close() {
		this.closed = true;
	}
}
const open = () => FakeES.all.filter((e) => !e.closed);

function conv(id: string, status = 'running'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}
function detail(c: Session, isLive = true) {
	return { session: c, messages: [], view: isLive ? { roots: [] } : null } as never;
}

const project = { id: 'p1', name: 'Research', slug: 'research', organization_slug: 'acme' };
const props = (extra: object = {}) => ({ sessionID: 's1', stepName: 'Plan', project, organization: 'acme', onclose: vi.fn(), ...extra });

beforeEach(() => {
	FakeES.all = [];
	vi.stubGlobal('EventSource', FakeES);
	getMock.mockReset().mockImplementation(async (_c, _p, id) => detail(conv(id)));
	vi.mocked(listSessionEvents).mockReset().mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	vi.mocked(listSessionPage).mockReset().mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockReset().mockResolvedValue({ requests: [] } as never);
});
afterEach(() => {
	vi.unstubAllGlobals();
});

describe('StreamPanel (IMM-3214)', () => {
	it('opens the step session: header, status, link out, one stream, focus inside, and read-only', async () => {
		render(StreamPanel, props());
		const panel = screen.getByRole('dialog', { name: /Plan/ });
		expect(within(panel).getByRole('heading', { name: /Agent stream\s*Plan/ })).toBeTruthy();
		expect(within(panel).getByRole('link', { name: 'Open in Sessions' }).getAttribute('href')).toBe('/?session=s1');
		await waitFor(() => expect(screen.getByTestId('stream-panel-status').textContent).toBe('running'));
		expect(getMock).toHaveBeenCalledWith(expect.anything(), 'p1', 's1', expect.anything());
		await waitFor(() => expect(open()).toHaveLength(1));
		const url = new URL(FakeES.all[0].url, 'http://x');
		expect(url.pathname).toBe('/api/v1/projects/p1/sessions/s1/events/stream');
		expect(url.searchParams.get('organization')).toBe('acme');
		await waitFor(() => expect(panel.contains(document.activeElement)).toBe(true));
		// Read-only: no message box and no send.
		expect(within(panel).queryByRole('textbox')).toBeNull();
		expect(within(panel).queryByRole('button', { name: /Send/ })).toBeNull();
		expect(panel.getAttribute('aria-modal')).toBeNull();
	});

	it('switching to another step session tears the first one down before the next opens', async () => {
		const { rerender } = render(StreamPanel, props());
		await waitFor(() => expect(open()).toHaveLength(1));
		const first = FakeES.all[0];
		await rerender({ sessionID: 's2', stepName: 'Review' });
		expect(first.closed).toBe(true);
		await waitFor(() => expect(open()).toHaveLength(1));
		expect(open()[0].url).toContain('/sessions/s2/events/stream');
		expect(screen.getByRole('dialog', { name: /Review/ }).dataset.sessionId).toBe('s2');
		expect(screen.getByRole('link', { name: 'Open in Sessions' }).getAttribute('href')).toBe('/?session=s2');
		// A late answer for s1 never comes back to life: one stream, s2's.
		await new Promise((r) => setTimeout(r, 30));
		expect(open()).toHaveLength(1);
	});

	it('closing (unmounting) closes the stream and stops reading', async () => {
		const { unmount } = render(StreamPanel, props());
		await waitFor(() => expect(open()).toHaveLength(1));
		unmount();
		expect(open()).toHaveLength(0);
		const reads = getMock.mock.calls.length;
		await new Promise((r) => setTimeout(r, 1200));
		expect(getMock.mock.calls.length).toBe(reads);
	});

	it('a deleted session (404) says so, with the link, and opens no stream', async () => {
		getMock.mockRejectedValue(new ApiError(404, 'GET'));
		render(StreamPanel, props());
		const alert = await screen.findByTestId('stream-panel-error');
		expect(alert.getAttribute('role')).toBe('alert');
		expect(alert.textContent).toContain('This session was not found, or you do not have access to it.');
		expect(within(alert).getByRole('link', { name: 'Open in Sessions' }).getAttribute('href')).toBe('/?session=s1');
		expect(screen.getByTestId('stream-panel-status').textContent).toBe('Unavailable');
		expect(FakeES.all).toHaveLength(0);
	});

	it('an unreadable session (403) says so too', async () => {
		getMock.mockRejectedValue(new ApiError(403, 'GET'));
		render(StreamPanel, props());
		expect((await screen.findByTestId('stream-panel-error')).textContent).toContain('permission');
		expect(FakeES.all).toHaveLength(0);
	});

	it('Esc inside closes it; Close does too; Esc elsewhere does not', async () => {
		const onclose = vi.fn();
		render(StreamPanel, props({ onclose }));
		await fireEvent.keyDown(document.body, { key: 'Escape' });
		expect(onclose).not.toHaveBeenCalled();
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Close' }), { key: 'Escape' });
		expect(onclose).toHaveBeenCalledTimes(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Close' }));
		expect(onclose).toHaveBeenCalledTimes(2);
	});

	it('resizes from its handle, never under the minimum', async () => {
		render(StreamPanel, props());
		const panel = screen.getByTestId('stream-panel');
		const grip = screen.getByRole('button', { name: /Resize the agent stream/ });
		await fireEvent.keyDown(grip, { key: 'ArrowLeft' });
		expect(panel.style.width).toBe(`${STREAM_MIN_W}px`);
		await fireEvent.keyDown(grip, { key: 'ArrowLeft' });
		expect(panel.style.width).toBe(`${STREAM_MIN_W + STREAM_KEY_STEP}px`);
		await fireEvent.keyDown(grip, { key: 'ArrowRight' });
		await fireEvent.keyDown(grip, { key: 'ArrowRight' });
		expect(panel.style.width).toBe(`${STREAM_MIN_W}px`);
		// Bottom-right over the graph, like the inputs panel, and kept inside it.
		expect(source).toMatch(/\.stream-panel \{[^}]*position: absolute;[^}]*right: [^;]+;[^}]*bottom: [^;]+;[^}]*max-width: [^;]+;[^}]*max-height: [^;]+;/);
	});

	it('on a phone is a full-screen sheet with Close and no resize handle', async () => {
		render(StreamPanel, props({ phone: true }));
		const panel = screen.getByRole('dialog', { name: /Plan/ });
		expect(panel.classList.contains('sheet')).toBe(true);
		expect(panel.getAttribute('aria-modal')).toBe('true');
		expect(screen.queryByRole('button', { name: /Resize/ })).toBeNull();
		expect(screen.getByRole('button', { name: 'Close' })).toBeTruthy();
		expect(source).toMatch(/\.stream-panel\.sheet \{[^}]*position: fixed;[^}]*inset: 0;/);
	});
});
