import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { setSessionPermissionMode, type Session, type SessionMessage } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import ContextDialog from './ContextDialog.svelte';
import FollowUpBox from './FollowUpBox.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, setSessionPermissionMode: vi.fn() };
});

afterEach(() => {
	cleanup();
	vi.clearAllMocks();
});

// IMM-2586: the comms area. happy-dom does no layout, so line counts are pinned as structure (how many rows the
// area renders at rest) and the width claims as the rules themselves. Phone-width visuals are unverified.

const read = (f: string) => readFileSync(`src/lib/components/sessions/${f}`, 'utf8');

function msg(extra: Partial<SessionMessage>): SessionMessage {
	return { turn_id: 't1', queued: false, completed_at: null, sent_at: '2026-01-01T00:00:00Z', consumed_at: '2026-01-01T00:00:01Z', ...extra } as SessionMessage;
}

function box(opts: { running?: boolean; mode?: 'ask' | 'auto'; status?: string; waiting?: boolean; capped?: boolean; locked?: boolean } = {}) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv({
		id: 'c1',
		title: 'c1',
		status: opts.status ?? 'running',
		provider_name: 'Prov',
		model: 'model-x',
		permission_mode: opts.mode ?? 'ask',
		permission_mode_capped: opts.capped,
		permission_mode_locked: opts.locked,
		updated_at: '2026-01-01T00:00:00Z'
	} as unknown as Session);
	const agent = {
		id: 'a',
		name: 'Kit',
		state: 'AGENT_STATE_AWAITING_PERMISSION',
		children: [],
		question_requests: [],
		permission_requests: opts.waiting
			? [{ request_id: 'p1', tool_call_id: 'c', tool_name: 'Bash', input_json: '{}', input_truncated: false, answered: false, suggestions: [], always_allow: [] }]
			: []
	};
	ctrl.session.view = { roots: [agent], lost: false } as never;
	ctrl.session.messages = opts.running ? [msg({})] : [msg({ completed_at: '2026-01-01T00:00:09Z', success: true, failure: '' })];
	const result = render(FollowUpBox, { ctrl, s: ctrl.session, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
	return { ctrl, ...result };
}

describe('the merged status line (IMM-2586)', () => {
	it('is one row holding the status text and Stop on the left and the icons on the right', () => {
		box({ running: true, mode: 'ask' });
		const row = screen.getByTestId('status-row');
		const lead = within(row).getByTestId('status-lead');
		const icons = within(row).getByTestId('status-icons');
		expect(within(lead).getByTestId('stop-turn')).toBeTruthy();
		expect(lead.compareDocumentPosition(icons) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		for (const t of ['permission-mode', 'context-button', 'agents-running']) expect(within(icons).getByTestId(t)).toBeTruthy();
		expect(within(icons).getByRole('button', { name: 'Filters' })).toBeTruthy();
		expect(within(lead).queryByTestId('permission-mode')).toBeNull();
	});

	it('passes the capped and locked marks from the session read to the mode control (IMM-2928)', async () => {
		box({ mode: 'ask', capped: true, locked: true });
		const b = screen.getByRole('button', { name: 'Permission mode: Manual (Auto needs permission)' });
		await fireEvent.click(b);
		expect((screen.getByRole('button', { name: 'Turn on Auto' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('orders the icons Auto, context, filters, agents', () => {
		box({ mode: 'ask' });
		const icons = screen.getByTestId('status-icons');
		const names = [...icons.querySelectorAll('button')].filter((b) => !b.closest('[role="dialog"]')).map((b) => b.getAttribute('data-testid') ?? b.getAttribute('aria-label'));
		expect(names).toEqual(['Permission mode: Manual', 'context-button', 'Filters', 'agents-running']);
	});

	it('is the row (which holds the model and image links, IMM-2868), then the composer, and nothing else', () => {
		const { container } = box({ running: false });
		const follow = container.querySelector('.follow')!;
		expect([...follow.children].map((c) => c.getAttribute('data-testid'))).toEqual(['status-row', 'composer']);
		expect(screen.queryByTestId('stop-turn')).toBeNull();
	});

	it('renders no waiting bar, and no padding or border for one, when nothing waits', () => {
		const { container } = box({ running: true });
		expect(screen.queryByTestId('waiting-bar')).toBeNull();
		expect(container.querySelector('.waiting')).toBeNull();
		expect([...container.querySelector('.follow')!.children].map((c) => c.getAttribute('data-testid'))).toEqual(['status-row', 'composer']);
	});

	it('puts the waiting bar between the row and the composer while something waits', () => {
		const { container } = box({ running: true, waiting: true });
		expect([...container.querySelector('.follow')!.children].map((c) => c.getAttribute('data-testid'))).toEqual(['status-row', 'waiting-bar', 'composer']);
	});

	it('shows the model and the image in the status row, on the same line as the indicators (IMM-2868), and keeps them in the context button title', () => {
		box();
		const row = screen.getByTestId('status-row');
		const links = within(row).getByTestId('session-links');
		expect(links.textContent).toContain('model-x');
		expect(links.textContent).toContain('Stock');
		expect(row.querySelector('.icons')!.contains(links)).toBe(false);
		expect(screen.queryByTestId('status-model')).toBeNull();
		expect(screen.queryByTestId('session-image')).toBeNull();
		expect(screen.getByTestId('context-button').getAttribute('title')).toContain('Prov \u00b7 model-x');
	});

	it('gives each name its full text as title and in its accessible name, so a clipped one is still readable', () => {
		box();
		const model = screen.getByTestId('model-link');
		expect(model.getAttribute('title')).toBe('model-x');
		expect(model.getAttribute('aria-label')).toBe('Change model: model-x');
		const image = screen.getByTestId('image-link');
		expect(image.getAttribute('aria-label')).toBe('Change image: Stock');
		expect(image.getAttribute('title')).toBe('Stock');
	});

	it('shows the model and image in the context dialog', () => {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv({ id: 'c1', title: 'c1', status: 'running', provider_name: 'Prov', model: 'model-x', updated_at: 'x' } as unknown as Session);
		render(ContextDialog, { open: true, ctrl, s: ctrl.session });
		expect(screen.getByTestId('context-model').textContent).toContain('Prov · model-x');
		expect(screen.getByTestId('context-image').textContent).toContain('Stock');
	});

	it('lists the session\'s MCP servers in the context dialog, flagging one that needs attention, and nothing when it has none (IMM-2678)', () => {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv({
			id: 'c1', title: 'c1', status: 'running', provider_name: 'Prov', model: 'model-x', updated_at: 'x',
			mcp_servers: [{ name: 'monarch', status: 'needs_auth' }, { name: 'docs', status: 'connected' }]
		} as unknown as Session);
		const { unmount } = render(ContextDialog, { open: true, ctrl, s: ctrl.session });
		expect(screen.getByTestId('context-mcp').textContent).toBe('MCP servers: monarch (needs reconnecting in project settings), docs');
		unmount();
		ctrl.session = newConv({ id: 'c2', title: 'c2', status: 'running', provider_name: 'Prov', model: 'model-x', updated_at: 'x' } as unknown as Session);
		render(ContextDialog, { open: true, ctrl, s: ctrl.session });
		expect(screen.queryByTestId('context-mcp')).toBeNull();
	});

	it('keeps every existing control reachable by name', () => {
		box({ running: true });
		for (const name of ['Stop turn', 'Filters', 'Options', 'Attach files', 'Send']) expect(screen.getAllByRole('button', { name: new RegExp(`^${name}`) }).length).toBeGreaterThan(0);
		expect(screen.getByRole('button', { name: /^Permission mode/ })).toBeTruthy();
		expect(screen.getByTestId('agents-running')).toBeTruthy();
		expect(screen.getByTestId('context-button')).toBeTruthy();
	});
});

describe('Auto in the status row (IMM-2586)', () => {
	it('is named for the mode and shows no chip in Ask', () => {
		box({ mode: 'ask' });
		expect(screen.getByRole('button', { name: 'Permission mode: Manual' })).toBeTruthy();
		expect(screen.queryByTestId('auto-badge')).toBeNull();
	});

	it('shows the Auto chip while Auto is on, and the button is named Auto', () => {
		box({ mode: 'auto' });
		expect(within(screen.getByTestId('status-row')).getByTestId('auto-badge').getAttribute('aria-label')).toContain('Auto');
		expect(screen.getByRole('button', { name: 'Permission mode: Auto' })).toBeTruthy();
	});

	it('keeps the chip visible at every width: it has no display rule under a media query', () => {
		const css = read('PermissionModeControl.svelte');
		expect(css).not.toContain('@media');
		expect(css).not.toMatch(/\.badge\s*{[^}]*display:\s*none/);
	});

	it('has a 44px target at every width', () => {
		const rule = read('PermissionModeControl.svelte').match(/\.icon\s*{[^}]*}/)![0];
		expect(rule).toContain('min-width: var(--touch, 44px)');
		expect(rule).toContain('min-height: var(--touch, 44px)');
	});

	it('still confirms before turning Auto on', async () => {
		vi.mocked(setSessionPermissionMode).mockResolvedValue({} as never);
		box({ mode: 'ask' });
		await fireEvent.click(screen.getByRole('button', { name: 'Permission mode: Manual' }));
		expect(setSessionPermissionMode).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		await waitFor(() => expect(setSessionPermissionMode).toHaveBeenCalledTimes(1));
		expect(vi.mocked(setSessionPermissionMode).mock.calls[0]).toContain('auto');
	});

	it('turns Auto off in one tap', async () => {
		vi.mocked(setSessionPermissionMode).mockResolvedValue({} as never);
		box({ mode: 'auto' });
		await fireEvent.click(screen.getByRole('button', { name: 'Permission mode: Auto' }));
		await waitFor(() => expect(setSessionPermissionMode).toHaveBeenCalledTimes(1));
		expect(vi.mocked(setSessionPermissionMode).mock.calls[0]).toContain('ask');
	});

	it('is gone from the session header source', () => {
		expect(read('SessionThread.svelte')).not.toContain('PermissionModeControl');
	});
});

describe('the one-line composer (IMM-2586)', () => {
	it('is the inline form: one row, the label hidden but the name kept, Send named Send', () => {
		box();
		const field = screen.getByRole('textbox', { name: 'Follow-up' });
		// The editor is the inline one-liner: its wrapper carries the inline class that gives it the 44px floor (below).
		expect(field.parentElement!.classList.contains('inline')).toBe(true);
		expect(screen.getByTestId('composer').classList.contains('inline')).toBe(true);
		expect(screen.getByRole('button', { name: 'Send' })).toBeTruthy();
	});

	it('puts Send inside the field, not beside it, and hides the label at every width', () => {
		const css = read('Composer.svelte');
		expect(css).toMatch(/\.row\.inline \.send\s*{[^}]*position:\s*absolute/);
		expect(css).toMatch(/\.composer\.inline \.lbl\s*{[^}]*clip-path:\s*inset\(50%\)/);
		expect(read('MessageEditor.svelte')).toMatch(/\.editor\.inline :global\(\.ProseMirror\)\s*{[^}]*min-height:\s*var\(--touch, 44px\)/);
	});

	it('grows with its text, up to a ceiling, then scrolls', () => {
		// A contenteditable grows by itself (the textarea needed a script to measure it), so the pin is the CSS that bounds it.
		const css = read('MessageEditor.svelte');
		const rule = css.match(/\.editor :global\(\.ProseMirror\)\s*{([^}]*)}/)![1];
		expect(rule).toMatch(/max-height:\s*30dvh/);
		expect(rule).toMatch(/overflow-y:\s*auto/);
		expect(rule).not.toMatch(/(^|[^-])height:/);
	});

	it('leaves the new-session composer in its full form', () => {
		expect(read('NewSession.svelte')).not.toMatch(/<Composer[^>]*\binline\b/s);
	});
});

describe('focus after turning Auto on (IMM-2586 review)', () => {
	it('returns focus to the Auto button after a successful confirm', async () => {
		vi.mocked(setSessionPermissionMode).mockResolvedValue({ mode: 'auto' } as never);
		box({ mode: 'ask' });
		const button = screen.getByRole('button', { name: 'Permission mode: Manual' });
		await fireEvent.click(button);
		await fireEvent.click(screen.getByRole('button', { name: 'Turn on Auto' }));
		await waitFor(() => expect(document.activeElement).toBe(button));
	});
});

	describe('the waiting row on a phone (IMM-2586 review)', () => {
	it('marks the row while something waits, and hides filters and agents then on a phone only', () => {
		box({ running: true, waiting: true });
		expect(screen.getByTestId('status-row').classList.contains('waiting')).toBe(true);
		const css = read('StatusRow.svelte');
		const phone = css.slice(css.indexOf('@media (max-width: 640px)'));
		expect(phone).toMatch(/\.status-row\.waiting \.glyph,\s*\.status-row\.waiting \.agents\s*{[^}]*display:\s*none/);
		expect(css.slice(0, css.indexOf('@media (max-width: 640px)'))).not.toContain('.status-row.waiting');
		// Auto, its chip and context stay.
		expect(phone).not.toMatch(/\.waiting[^{]*(\.opens|\.context|permission|badge)/);
	});

	it('does not mark the row when nothing waits', () => {
		box({ running: true });
		expect(screen.getByTestId('status-row').classList.contains('waiting')).toBe(false);
	});
});
