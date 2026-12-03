import { readFileSync } from 'node:fs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { ApiError, getSession, listSessionEvents, listSessionPage, restartSession, resumeSession, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv, reopenable, restartable, restarted, composerPlaceholder } from './sessionState';
import AgentsDialog from './AgentsDialog.svelte';
import FollowUpBox from './FollowUpBox.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionPage: vi.fn(),
		resumeSession: vi.fn(),
		restartSession: vi.fn()
	};
});

const getMock = getSession as ReturnType<typeof vi.fn>;
const resumeMock = resumeSession as ReturnType<typeof vi.fn>;
const restartMock = restartSession as ReturnType<typeof vi.fn>;

function conv(status: string, extra: Partial<Session> = {}): Session {
	return { id: 'c1', title: 'c1', status, provider_name: 'P', model: 'm', permission_mode: 'ask', updated_at: '2026-01-01T00:00:00Z', ...extra } as unknown as Session;
}

// IMM-2641: Resume in the session view, the composer after a reopen, Restart and the settings notice. happy-dom does
// no layout, so the phone width is pinned as the rules in the files; the visual at 390px is checked in a browser.

function open(c: Session, view: unknown = null, messages: unknown[] = []) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv(c);
	ctrl.session.view = view as never;
	ctrl.session.messages = messages as never;
	return ctrl;
}

const liveView = { roots: [], lost: false };

beforeEach(() => {
	getMock.mockReset();
	resumeMock.mockReset();
	restartMock.mockReset();
	(listSessionEvents as ReturnType<typeof vi.fn>).mockReset().mockResolvedValue({ events: [], next_after_seq: 0, has_more: false });
	(listSessionPage as ReturnType<typeof vi.fn>).mockReset().mockResolvedValue({ sessions: [] });
});

afterEach(() => cleanup());

describe('the composer after a reopen (IMM-2641)', () => {
	it('Resume applies the answer to the open session, so the composer enables with no reload', async () => {
		resumeMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('stopped'));
		expect(ctrl.followOpen).toBe(false);
		await ctrl.resume();
		expect(ctrl.session!.session.status).toBe('idle');
		expect(ctrl.followOpen).toBe(true);
	});

	it('an open stopped session reopened elsewhere (History) is read again and its composer enables', async () => {
		getMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('stopped'));
		expect(ctrl.followOpen).toBe(false);
		ctrl.reread();
		await waitFor(() => expect(ctrl.followOpen).toBe(true));
		expect(getMock).toHaveBeenCalledTimes(1);
	});

	it('a Resume the server refuses says why and leaves the session stopped', async () => {
		resumeMock.mockRejectedValue(new ApiError(409, 'POST', { title: 'Conflict', detail: 'the conversation has ended (failed) and cannot be resumed' } as never));
		const ctrl = open(conv('stopped'));
		await ctrl.resume();
		expect(ctrl.resumeError).toContain('cannot be resumed');
		expect(ctrl.session!.session.status).toBe('stopped');
		expect(ctrl.reopening).toBe(false);
	});

	it('only a stopped session that takes a second message is reopenable', () => {
		expect(reopenable(open(conv('stopped')).session)).toBe(true);
		expect(reopenable(open(conv('stopped', { single_reply: true })).session)).toBe(false);
		expect(reopenable(open(conv('failed')).session)).toBe(false);
		expect(reopenable(open(conv('idle')).session)).toBe(false);
	});
});

describe('Resume in the session view (IMM-2641)', () => {
	it('a stopped session shows Resume in place of the composer, and resuming brings the composer back enabled', async () => {
		resumeMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('stopped'));
		render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		expect(screen.getByTestId('resume-note')).toBeTruthy();
		expect(screen.queryByTestId('composer')).toBeNull();
		await fireEvent.click(screen.getByTestId('resume-button'));
		await waitFor(() => expect(screen.getByRole('textbox', { name: 'Follow-up' }).hasAttribute('aria-disabled')).toBe(false));
		expect(screen.queryByTestId('resume-note')).toBeNull();
		expect(resumeMock).toHaveBeenCalledTimes(1);
	});

	it('shows the server reason under a Resume that failed', async () => {
		resumeMock.mockRejectedValue(new ApiError(409, 'POST', { title: 'Conflict', detail: 'the session is busy, try again' } as never));
		const ctrl = open(conv('stopped'));
		render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		await fireEvent.click(screen.getByTestId('resume-button'));
		expect((await screen.findByRole('alert')).textContent).toContain('try again');
	});

	it('offers no Resume for a single-reply or a failed session', () => {
		for (const c of [conv('stopped', { single_reply: true }), conv('failed')]) {
			const ctrl = open(c);
			render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
			expect(screen.queryByTestId('resume-button')).toBeNull();
			cleanup();
		}
	});
});

describe('the settings notice and Restart (IMM-2641)', () => {
	const idleLive = (extra: Partial<Session> = {}) => open(conv('idle', extra), liveView);

	it('shows "Project settings changed. Restart to apply." only while a harness is up and the server says so', () => {
		const changed = idleLive({ settings_changed: true });
		render(FollowUpBox, { ctrl: changed, s: changed.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		expect(screen.getByTestId('settings-note').textContent).toContain('Project settings changed. Restart to apply.');
		expect(screen.getByTestId('restart-button')).toBeTruthy();
		cleanup();

		const plain = idleLive();
		render(FollowUpBox, { ctrl: plain, s: plain.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		expect(screen.queryByTestId('settings-note')).toBeNull();
		cleanup();

		// No harness up (stopped, or idle with no live view): the next launch reads everything, so no notice.
		const dormant = open(conv('idle', { settings_changed: true }));
		render(FollowUpBox, { ctrl: dormant, s: dormant.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		expect(screen.queryByTestId('settings-note')).toBeNull();
	});

	it('an idle session restarts on one tap and the answer replaces the live copy', async () => {
		restartMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = idleLive({ settings_changed: true });
		render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		await fireEvent.click(screen.getByTestId('restart-button'));
		await waitFor(() => expect(restartMock).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(ctrl.session!.view).toBeNull());
		expect(ctrl.session!.session.settings_changed).toBeFalsy();
		expect(ctrl.followOpen).toBe(true);
	});

	it('asks first while a turn is running, and Keep running sends nothing', async () => {
		restartMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('running'), liveView, [{ turn_id: 't1', queued: false, completed_at: null }]);
		render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		// The notice is not up, so Restart is reached from the Agents dialog: render that.
		cleanup();
		const open_ = true;
		render(AgentsDialog, { open: open_, s: ctrl.session!, ctrl });
		await fireEvent.click(screen.getByTestId('restart-button'));
		expect(screen.getByRole('group', { name: 'Restart this session?' }).textContent).toContain('This ends the current turn and stops any running sub-agents. Nothing runs until your next message.');
		expect(restartMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('restart-keep'));
		expect(restartMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('restart-button'));
		await fireEvent.click(screen.getByTestId('restart-yes'));
		await waitFor(() => expect(restartMock).toHaveBeenCalledTimes(1));
	});

	it('shows why a restart failed, with the server permission refusal in plain words', async () => {
		restartMock.mockRejectedValue(new ApiError(403, 'POST', { title: 'Forbidden' } as never));
		const ctrl = idleLive({ settings_changed: true });
		render(FollowUpBox, { ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });
		await fireEvent.click(screen.getByTestId('restart-button'));
		expect((await screen.findByText('You do not have permission to do that.')).getAttribute('role')).toBe('alert');
	});

	it('is offered only with a harness up, and never for a single-reply session', () => {
		expect(restartable(idleLive().session)).toBe(true);
		expect(restartable(open(conv('stopped')).session)).toBe(false);
		expect(restartable(open(conv('idle')).session)).toBe(false);
		expect(restartable(open(conv('running', { single_reply: true }), liveView).session)).toBe(false);
	});

	it('does nothing for a session it cannot restart', async () => {
		const ctrl = open(conv('stopped'));
		await ctrl.restart();
		expect(restartMock).not.toHaveBeenCalled();
	});

	it('the Agents dialog carries Restart in its header', () => {
		const ctrl = idleLive();
		render(AgentsDialog, { open: true, s: ctrl.session!, ctrl });
		expect(screen.getByTestId('agents-head').querySelector('[data-testid="restart-button"]')).toBeTruthy();
	});
});

describe('after a restart (IMM-2641)', () => {
	const restartedConv = () => open(conv('idle', { summary: { end_reason: 'restart' } as never }));
	const props = (ctrl: SessionController) => ({ ctrl, s: ctrl.session!, onfilters: () => {}, onagents: () => {}, oncontext: () => {} });

	it('says the next message starts it with the current settings, and the composer placeholder agrees', () => {
		const ctrl = restartedConv();
		render(FollowUpBox, props(ctrl));
		expect(screen.getByTestId('restarted-note').textContent).toBe('Restarted. Your next message starts it with the current settings.');
		expect(composerPlaceholder(ctrl.session!)).toBe('Message to start it with the current settings');
		expect(screen.getByRole('textbox', { name: 'Follow-up' }).getAttribute('aria-placeholder')).toBe('Message to start it with the current settings');
		expect(document.querySelector('[data-placeholder="Message to start it with the current settings"]')).toBeTruthy();
	});

	it('holds from the stored summary alone, so it survives a reload, and only while idle with no harness', () => {
		expect(restarted(restartedConv().session)).toBe(true);
		expect(restarted(open(conv('idle')).session)).toBe(false);
		expect(restarted(open(conv('idle', { summary: { end_reason: 'rollout' } as never })).session)).toBe(false);
		expect(restarted(open(conv('stopped', { summary: { end_reason: 'restart' } as never })).session)).toBe(false);
		expect(restarted(open(conv('idle', { summary: { end_reason: 'restart' } as never }), liveView).session)).toBe(false);
	});

	it('appears after Restart is confirmed, in place of the notice and the button', async () => {
		restartMock.mockResolvedValue({ session: conv('idle', { summary: { end_reason: 'restart' } as never }), messages: [], view: null });
		const ctrl = open(conv('idle', { settings_changed: true }), liveView);
		render(FollowUpBox, props(ctrl));
		expect(screen.queryByTestId('restarted-note')).toBeNull();
		await fireEvent.click(screen.getByTestId('restart-button'));
		await waitFor(() => expect(screen.getByTestId('restarted-note')).toBeTruthy());
		expect(screen.queryByTestId('settings-note')).toBeNull();
	});
});

describe('at phone width (IMM-2641)', () => {
	const read = (f: string) => readFileSync(`src/lib/components/sessions/${f}`, 'utf8');
	it('the new controls are touch targets that wrap rather than overflow at 640px and under', () => {
		const restart = read('RestartSession.svelte');
		expect(restart).toMatch(/@media \(max-width: 640px\)[\s\S]*min-height: var\(--touch, 44px\)/);
		expect(restart).toContain('flex-wrap: wrap');
		const box = read('FollowUpBox.svelte');
		expect(box).toMatch(/\.resume \{[\s\S]*min-height: var\(--touch, 44px\)/);
		expect(box).toMatch(/\.settings-note,\s*\.restarted-note,\s*\.resume-note \{[\s\S]*flex-wrap: wrap/);
	});
});
