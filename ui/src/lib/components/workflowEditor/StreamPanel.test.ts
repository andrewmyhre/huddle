import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { ApiError, getSession, listProjectFiles, listRequests, listUsers, listSessionEvents, listSessionPage, type LabEvent, type Session } from '$lib/api';
import StreamPanel, { STREAM_EDGE, STREAM_KEY_STEP, STREAM_MIN_W } from './StreamPanel.svelte';

// IMM-3214: the agent stream popout. The session's reads are stubbed and EventSource is a fake, as the session
// controller's own tests do (sessionStream.test.ts); nothing reaches a server or a model.
vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionPage: vi.fn(),
		listRequests: vi.fn(),
		listProjectFiles: vi.fn(),
		listUsers: vi.fn()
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
function detail(c: Session, isLive = true, extra: object = {}) {
	return { session: c, messages: [], view: isLive ? { roots: [] } : null, ...extra } as never;
}
const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-12-11T10:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;

const project = { id: 'p1', name: 'Research', slug: 'research', organization_slug: 'acme' };
const props = (extra: object = {}) => ({ sessionID: 's1', stepName: 'Plan', project, organization: 'acme', onclose: vi.fn(), ...extra });

beforeEach(() => {
	FakeES.all = [];
	vi.stubGlobal('EventSource', FakeES);
	getMock.mockReset().mockImplementation(async (_c, _p, id) => detail(conv(id)));
	vi.mocked(listSessionEvents).mockReset().mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	vi.mocked(listSessionPage).mockReset().mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockReset().mockResolvedValue({ requests: [] } as never);
	vi.mocked(listUsers).mockReset().mockResolvedValue([]);
	vi.mocked(listProjectFiles).mockReset().mockResolvedValue({ path: 'notes', truncated: false, entries: [{ name: 'plan.md', kind: 'file', size: 1, mod_time: '2026-12-11T00:00:00Z' }] } as never);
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

	it('switching while the first session is still loading keeps only the second session alive', async () => {
		let answerFirst: (v: unknown) => void = () => {};
		getMock.mockImplementation((_c, _p, id) => (id === 's1' ? new Promise((r) => (answerFirst = r)) : Promise.resolve(detail(conv(id)))) as never);
		const { rerender } = render(StreamPanel, props());
		await waitFor(() => expect(getMock.mock.calls.some((c) => c[2] === 's1')).toBe(true));
		await rerender({ sessionID: 's2', stepName: 'Review' });
		await waitFor(() => expect(open()).toHaveLength(1));
		expect(open()[0].url).toContain('/sessions/s2/events/stream');
		// s1's read answers late: its controller is gone, so nothing opens for it and the panel stays on s2.
		answerFirst(detail(conv('s1')));
		await new Promise((r) => setTimeout(r, 50));
		expect(open()).toHaveLength(1);
		expect(FakeES.all.filter((e) => e.url.includes('/sessions/s1/'))).toHaveLength(0);
		await waitFor(() => expect(screen.getByTestId('stream-panel-status').textContent).toBe('running'));
		expect(screen.getByTestId('stream-panel').dataset.sessionId).toBe('s2');
		const reads = getMock.mock.calls.filter((c) => c[2] === 's1').length;
		await new Promise((r) => setTimeout(r, 1200));
		expect(getMock.mock.calls.filter((c) => c[2] === 's1').length).toBe(reads);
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
	});

	it('on a phone is a full-screen sheet with Close and no resize handle', async () => {
		render(StreamPanel, props({ phone: true }));
		const panel = screen.getByRole('dialog', { name: /Plan/ });
		expect(panel.classList.contains('sheet')).toBe(true);
		expect(panel.getAttribute('aria-modal')).toBe('true');
		expect(screen.queryByRole('button', { name: /Resize/ })).toBeNull();
		expect(screen.getByRole('button', { name: 'Close' })).toBeTruthy();
	});
});

describe('StreamPanel is read-only (IMM-3214 review)', () => {
	it('an attachment menu has Open and Open folder, never Move or Delete', async () => {
		const message = {
			n: 1,
			message: 'see the plan',
			prompt_id: 'p',
			turn_id: 't',
			sent_at: '2026-12-11T10:00:00Z',
			completed_at: '2026-12-11T10:00:30Z',
			success: true,
			created_by: 'u',
			queued: false,
			consumed_at: null,
			fresh: false,
			attachments: [{ project_path: 'notes/plan.md', name: 'plan.md', media_type: 'text/markdown', sniffed_media_type: 'text/markdown', size_bytes: 1 }]
		};
		getMock.mockImplementation(async (_c, _p, id) => detail(conv(id, 'idle'), true, { messages: [message] }));
		render(StreamPanel, props());
		await fireEvent.click(await screen.findByRole('button', { name: 'Actions for plan.md' }));
		const menu = await screen.findByRole('menu');
		const items = within(menu)
			.getAllByRole('menuitem')
			.map((i) => i.textContent);
		expect(items).toEqual(['Open', 'Open folder']);
		expect(within(menu).queryByRole('menuitem', { name: /Move/ })).toBeNull();
		expect(within(menu).queryByRole('menuitem', { name: /Delete/ })).toBeNull();
	});

	it('a held permission and a held question show no controls, only "answer in Sessions" with the link', async () => {
		const held = { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{}', input_truncated: false, answered: false, suggestions: [{ id: 'g1', rule: 'Bash(ls:*)' }], always_allow: [] };
		const asked = { request_id: 'q1', questions: [{ question: 'Which branch?', header: 'Branch', options: [{ label: 'main', description: 'the default' }, { label: 'dev' }] }] };
		const view = { roots: [{ id: 'a', permission_requests: [held], question_requests: [{ ...asked, answered: false }] }] };
		getMock.mockImplementation(async (_c, _p, id) => ({ session: conv(id), messages: [], view }) as never);
		vi.mocked(listSessionEvents).mockResolvedValue({
			events: [ev(1, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{"command":"ls"}' }), ev(2, 'question_asked', asked)],
			next_after_seq: 2
		} as never);
		render(StreamPanel, props());
		const panel = screen.getByTestId('stream-panel');
		await waitFor(() => expect(within(panel).getByText(/The agent wants to run Bash/)).toBeTruthy());
		await waitFor(() => expect(within(panel).getAllByText('Which branch?').length).toBeGreaterThan(0));
		const notes = within(panel).getAllByTestId('answer-in-sessions');
		expect(notes).toHaveLength(2);
		for (const n of notes) {
			expect(n.textContent?.replace(/\s+/g, ' ').trim()).toBe('Waiting for an answer: answer in Sessions.');
			expect(within(n).getByRole('link', { name: 'Sessions' }).getAttribute('href')).toBe('/?session=s1');
		}
		// The question's options are listed, as text.
		expect(within(panel).getByText('main')).toBeTruthy();
		expect(within(panel).getByText('the default')).toBeTruthy();
		// Nothing to answer with: no Allow, Deny, reason, rule boxes, choices, own answer or Send.
		for (const name of ['Allow', 'Deny', 'Always allow', /^Send/]) expect(within(panel).queryByRole('button', { name })).toBeNull();
		expect(within(panel).queryByRole('textbox')).toBeNull();
		expect(within(panel).queryByRole('checkbox')).toBeNull();
		expect(within(panel).queryByRole('radio')).toBeNull();
	});

	it('a failed turn says "Turn failed <time>." and points to Open in Sessions, not to sending a message', async () => {
		const failed = {
			n: 1,
			message: 'go',
			prompt_id: 'p',
			turn_id: 't',
			sent_at: '2026-12-11T10:00:00Z',
			consumed_at: '2026-12-11T10:00:00Z',
			completed_at: '2026-12-11T10:00:30Z',
			success: false,
			failure: 'error',
			created_by: 'u',
			queued: false,
			fresh: false
		};
		getMock.mockImplementation(async (_c, _p, id) => detail(conv(id, 'idle'), true, { messages: [failed] }));
		render(StreamPanel, props());
		const status = await screen.findByTestId('stream-status');
		expect(status.dataset.kind).toBe('failed');
		expect(status.textContent?.trim()).toMatch(/^Turn failed [^.]+\. Open in Sessions$/);
		expect(status.textContent).not.toContain('Send a message');
		expect(within(status).getByRole('link', { name: 'Open in Sessions' }).getAttribute('href')).toBe('/?session=s1');
	});
});

describe('StreamPanel size and place (IMM-3214 review)', () => {
	/** The graph area the panel floats in, with the editor's floating panel (`above`) 200px tall at its top. */
	function area() {
		const host = document.body.appendChild(document.createElement('div'));
		const above = host.appendChild(document.createElement('div'));
		vi.spyOn(above, 'getBoundingClientRect').mockReturnValue({ top: 0, bottom: 200, left: 0, right: 0, width: 0, height: 200 } as DOMRect);
		vi.spyOn(host, 'getBoundingClientRect').mockReturnValue({ top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 } as DOMRect);
		return { host, above };
	}
	beforeEach(() => {
		// jsdom has no layout (nor offsetParent): the panel floats in its parent, which is as big as the window.
		Object.defineProperty(HTMLElement.prototype, 'offsetParent', {
			configurable: true,
			get(this: HTMLElement) {
				return this.parentElement;
			}
		});
		vi.stubGlobal('innerWidth', 1200);
		vi.stubGlobal('innerHeight', 800);
	});
	afterEach(() => {
		delete (HTMLElement.prototype as { offsetParent?: unknown }).offsetParent;
		document.body.innerHTML = '';
	});

	it('stays below the floating toolbar and inputs: its tallest leaves them uncovered', async () => {
		const { host, above } = area();
		render(StreamPanel, { target: host, props: props({ above }) });
		const panel = screen.getByTestId('stream-panel');
		const tallest = 800 - 200 - 2 * STREAM_EDGE;
		expect(panel.style.maxHeight).toBe(`${tallest}px`);
		const grip = screen.getByRole('button', { name: /Resize the agent stream/ });
		for (let i = 0; i < 40; i++) await fireEvent.keyDown(grip, { key: 'ArrowUp' });
		expect(panel.style.height).toBe(`${tallest}px`);
	});

	it('refits on a window resize: a smaller window shrinks a resized panel into the room left', async () => {
		const { host, above } = area();
		render(StreamPanel, { target: host, props: props({ above }) });
		const panel = screen.getByTestId('stream-panel');
		const grip = screen.getByRole('button', { name: /Resize the agent stream/ });
		for (let i = 0; i < 40; i++) await fireEvent.keyDown(grip, { key: 'ArrowUp' });
		for (let i = 0; i < 60; i++) await fireEvent.keyDown(grip, { key: 'ArrowLeft' });
		expect(panel.style.width).toBe(`${1200 - 2 * STREAM_EDGE}px`);
		vi.stubGlobal('innerWidth', 700);
		vi.stubGlobal('innerHeight', 500);
		await fireEvent(window, new Event('resize'));
		expect(panel.style.width).toBe(`${700 - 2 * STREAM_EDGE}px`);
		expect(panel.style.height).toBe(`${500 - 200 - 2 * STREAM_EDGE}px`);
		expect(panel.style.maxHeight).toBe(`${500 - 200 - 2 * STREAM_EDGE}px`);
	});

	it('a drag resizes, and ends when the pointer capture is lost or the button is found up', async () => {
		const { host } = area();
		render(StreamPanel, { target: host, props: props() });
		const panel = screen.getByTestId('stream-panel');
		vi.spyOn(panel, 'getBoundingClientRect').mockReturnValue({ top: 0, bottom: 300, left: 0, right: 400, width: 400, height: 300 } as DOMRect);
		const grip = screen.getByRole('button', { name: /Resize the agent stream/ });
		const drag = async () => {
			await fireEvent.pointerDown(grip, { button: 0, buttons: 1, pointerId: 1, clientX: 500, clientY: 500 });
			await fireEvent.pointerMove(grip, { buttons: 1, pointerId: 1, clientX: 450, clientY: 480 });
			expect(panel.style.width).toBe('450px');
			expect(panel.style.height).toBe('320px');
		};
		await drag();
		// The capture is lost (the browser took the pointer): later moves do nothing.
		await fireEvent(grip, Object.assign(new Event('lostpointercapture'), { pointerId: 1 }));
		await fireEvent.pointerMove(grip, { buttons: 1, pointerId: 1, clientX: 300, clientY: 300 });
		expect(panel.style.width).toBe('450px');
		// A move with the button up (its pointerup went elsewhere) ends the drag too.
		await drag();
		await fireEvent.pointerMove(grip, { buttons: 0, pointerId: 1, clientX: 300, clientY: 300 });
		expect(panel.style.width).toBe('450px');
		await fireEvent.pointerMove(grip, { buttons: 1, pointerId: 1, clientX: 300, clientY: 300 });
		expect(panel.style.width).toBe('450px');
		expect(panel.style.height).toBe('320px');
	});

	it('on a phone the page behind the sheet is inert while it is open', async () => {
		const outside = document.body.appendChild(document.createElement('button'));
		outside.textContent = 'Behind';
		const { host } = area();
		const view = render(StreamPanel, { target: host, props: props({ phone: true }) });
		expect(outside.hasAttribute('inert')).toBe(true);
		expect(screen.getByTestId('stream-panel').closest('[inert]')).toBeNull();
		view.unmount();
		expect(outside.hasAttribute('inert')).toBe(false);
	});
});
