import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { ApiError, changeSessionModel, listProjectProviders, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { modelOptions, newConv } from './sessionState';
import FollowUpBox from './FollowUpBox.svelte';
import ContextDialog from './ContextDialog.svelte';
import ChangeModel from './ChangeModel.svelte';
import AgentsDialog from './AgentsDialog.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, changeSessionModel: vi.fn(), listProjectProviders: vi.fn() };
});

const changeMock = changeSessionModel as ReturnType<typeof vi.fn>;
const providersMock = listProjectProviders as ReturnType<typeof vi.fn>;

const choices = {
	default: null,
	providers: [
		{ id: 'p1', name: 'Claude', accepts_temperature: false, models: ['m-1', 'm-2'] },
		{ id: 'p2', name: 'Second', accepts_temperature: true, models: ['m-1'] }
	]
};

function conv(status: string, extra: Partial<Session> = {}): Session {
	return { id: 'c1', title: 'c1', status, provider_id: 'p1', provider_name: 'Claude', model: 'm-1', permission_mode: 'ask', updated_at: '2026-01-01T00:00:00Z', ...extra } as unknown as Session;
}

function open(c: Session, messages: unknown[] = []) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv(c);
	ctrl.session.messages = messages as never;
	return ctrl;
}

// IMM-2790: the links live under the message input, so this renders the follow-up box.
const dialog = (ctrl: SessionController) => render(FollowUpBox, { ctrl, s: ctrl.session! });
const openMenu = async () => {
	await fireEvent.click(screen.getByTestId('model-link'));
	return screen.findAllByRole('menuitemradio');
};

beforeEach(() => {
	changeMock.mockReset();
	providersMock.mockReset().mockResolvedValue(choices);
});
afterEach(() => cleanup());

// IMM-2716: Change model in the Context dialog. happy-dom does no layout, so the phone width is a headless
// browser check, not asserted here.

describe('modelOptions (IMM-2716)', () => {
	it('lists the allowed pairs provider by provider and marks only the session own', () => {
		const o = modelOptions(choices as never, 'p1', 'm-1');
		expect(o.map((x) => `${x.label}${x.current ? '*' : ''}`)).toEqual(['Claude · m-1*', 'Claude · m-2', 'Second · m-1']);
	});

	it('keeps a pair the project no longer allows, marked, so the picker reads true', () => {
		const o = modelOptions(choices as never, 'p1', 'gone');
		expect(o[0]).toMatchObject({ model: 'gone', current: true });
		expect(o.filter((x) => x.current)).toHaveLength(1);
	});
});

describe('Change model (IMM-2716, IMM-2790)', () => {
	it('is a link whose text is the current model, and reads the choices only when the menu opens', async () => {
		dialog(open(conv('idle')));
		expect(screen.getByTestId('model-link').textContent).toBe('m-1');
		expect(providersMock).not.toHaveBeenCalled();
		const items = await openMenu();
		expect(items.map((o) => `${o.textContent!.trim()}${o.getAttribute('aria-checked') === 'true' ? '*' : ''}`)).toEqual(['Claude · m-1*', 'Claude · m-2', 'Second · m-1']);
		expect(providersMock).toHaveBeenCalledTimes(1);
	});

	it('sits in the status row, not in the options panel (IMM-2868)', () => {
		const ctrl = open(conv('idle'));
		render(FollowUpBox, { ctrl, s: ctrl.session! });
		const panel = document.getElementById(screen.getByLabelText('Options').getAttribute('aria-controls')!)!;
		expect(panel.querySelector('[data-testid="change-model"], [data-testid="change-image"]')).toBeNull();
		const links = screen.getByTestId('session-links');
		expect(links.querySelector('[data-testid="change-model"]')).toBeTruthy();
		expect(links.querySelector('[data-testid="change-image"]')).toBeTruthy();
		expect(screen.getByTestId('status-row').contains(links)).toBe(true);
	});

	it('leaves no empty links row for a single-reply session', () => {
		const ctrl = open(conv('idle', { single_reply: true }));
		render(FollowUpBox, { ctrl, s: ctrl.session! });
		expect(screen.queryByTestId('session-links')).toBeNull();
	});

	it('picking a pair sends it and the answer replaces the open session, with no confirmation while idle', async () => {
		changeMock.mockResolvedValue({ session: conv('idle', { provider_id: 'p2', provider_name: 'Second', model: 'm-1' }), messages: [], view: null });
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		const items = await openMenu();
		await fireEvent.click(items[2]);
		await waitFor(() => expect(changeMock).toHaveBeenCalledTimes(1));
		expect(changeMock.mock.calls[0].slice(1)).toEqual(['proj', 'c1', { provider_id: 'p2', model: 'm-1' }]);
		await waitFor(() => expect(ctrl.session!.session.provider_name).toBe('Second'));
		expect(screen.queryByTestId('model-yes')).toBeNull();
		expect(screen.queryByRole('menu')).toBeNull();
		expect(screen.getByTestId('model-cross-provider').textContent).toBe("Another provider may not accept this conversation's history; if the next reply fails, switch back.");
	});

	it('picking the current pair sends nothing', async () => {
		const items = await (async () => (dialog(open(conv('idle'))), openMenu()))();
		await fireEvent.click(items[0]);
		expect(changeMock).not.toHaveBeenCalled();
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('a same-provider change shows no history warning', async () => {
		changeMock.mockResolvedValue({ session: conv('idle', { model: 'm-2' }), messages: [], view: null });
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		await waitFor(() => expect(ctrl.session!.session.model).toBe('m-2'));
		expect(screen.queryByTestId('model-cross-provider')).toBeNull();
	});

	it('asks first while a turn is running, and Keep running sends nothing', async () => {
		changeMock.mockResolvedValue({ session: conv('idle', { model: 'm-2' }), messages: [], view: null });
		const ctrl = open(conv('running'), [{ turn_id: 't1', queued: false, completed_at: null }]);
		ctrl.session!.view = { roots: [], lost: false } as never;
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		const group = screen.getByRole('group', { name: 'Change the model?' });
		expect(group.textContent).toContain('This ends the current turn and any running sub-agents.');
		await waitFor(() => expect(document.activeElement).toBe(group));
		expect(changeMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('model-keep'));
		expect(changeMock).not.toHaveBeenCalled();
		expect(screen.queryByRole('group', { name: 'Change the model?' })).toBeNull();
		await fireEvent.click((await openMenu())[1]);
		await fireEvent.click(screen.getByTestId('model-yes'));
		await waitFor(() => expect(changeMock).toHaveBeenCalledTimes(1));
	});

	it('shows the cross-provider warning in the confirmation for another provider only', async () => {
		const ctrl = open(conv('running'), [{ turn_id: 't1', queued: false, completed_at: null }]);
		ctrl.session!.view = { roots: [], lost: false } as never;
		dialog(ctrl);
		await fireEvent.click((await openMenu())[2]);
		const group = screen.getByRole('group', { name: 'Change the model?' });
		expect(group.querySelector('[data-testid="model-cross-provider"]')?.textContent).toBe("Another provider may not accept this conversation's history; if the next reply fails, switch back.");
		await fireEvent.click(screen.getByTestId('model-keep'));
		await fireEvent.click((await openMenu())[1]);
		expect(screen.getByRole('group', { name: 'Change the model?' }).querySelector('[data-testid="model-cross-provider"]')).toBeNull();
	});

	it('is aria-disabled, not disabled, while a change is in flight, keeping focus and ignoring clicks', async () => {
		changeMock.mockReturnValue(new Promise(() => {}));
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		const link = screen.getByTestId('model-link');
		await fireEvent.click((await openMenu())[1]);
		await waitFor(() => expect(link.getAttribute('aria-disabled')).toBe('true'));
		expect((link as HTMLButtonElement).disabled).toBe(false);
		expect(link.title).toBe('m-1');
		await fireEvent.click(link);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('closes the menu when something scrolls', async () => {
		dialog(open(conv('idle')));
		await openMenu();
		await fireEvent.scroll(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('shows the server reason when the change is refused and leaves the session as it was', async () => {
		changeMock.mockRejectedValue(new ApiError(422, 'PUT', { title: 'Unprocessable', detail: 'the project may not use model m-2 on this provider' } as never));
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		expect((await screen.findByTestId('model-error')).textContent).toContain('may not use model m-2');
		expect(ctrl.session!.session.model).toBe('m-1');
		expect(ctrl.changingModel).toBe(false);
		expect(screen.getByTestId('model-link').getAttribute('aria-disabled')).toBeNull();
	});

	it('is not offered for a single-reply or a failed session', () => {
		for (const c of [conv('idle', { single_reply: true }), conv('failed')]) {
			const ctrl = open(c);
			render(ChangeModel, { ctrl, s: ctrl.session! });
			expect(screen.queryByTestId('change-model')).toBeNull();
			cleanup();
		}
		expect(providersMock).not.toHaveBeenCalled();
	});

	it('says why the choices could not be loaded, in the menu', async () => {
		providersMock.mockRejectedValue(new ApiError(500, 'GET', { title: 'Internal' } as never));
		dialog(open(conv('idle')));
		await fireEvent.click(screen.getByTestId('model-link'));
		expect((await screen.findByRole('alert')).textContent).toContain('Internal');
	});
});

describe('the model menu is a menu button (IMM-2790)', () => {
	const key = (el: Element, k: string) => fireEvent.keyDown(el, { key: k });

	it('has the ARIA menu-button wiring and 44px-target classes', async () => {
		dialog(open(conv('idle')));
		const link = screen.getByTestId('model-link');
		expect(link.getAttribute('aria-haspopup')).toBe('menu');
		expect(link.getAttribute('aria-expanded')).toBe('false');
		await openMenu();
		expect(link.getAttribute('aria-expanded')).toBe('true');
		const menu = screen.getByRole('menu', { name: 'Change model' });
		expect(link.getAttribute('aria-controls')).toBe(menu.id);
	});

	it('opens on the current item, and arrows, Home and End move, wrapping', async () => {
		dialog(open(conv('idle')));
		const items = await openMenu();
		await waitFor(() => expect(document.activeElement).toBe(items[0]));
		const menu = screen.getByRole('menu');
		await key(menu, 'ArrowDown');
		expect(document.activeElement).toBe(items[1]);
		await key(menu, 'End');
		expect(document.activeElement).toBe(items[2]);
		await key(menu, 'ArrowDown');
		expect(document.activeElement).toBe(items[0]);
		await key(menu, 'ArrowUp');
		expect(document.activeElement).toBe(items[2]);
		await key(menu, 'Home');
		expect(document.activeElement).toBe(items[0]);
	});

	it('ArrowUp on the link opens on the last item', async () => {
		dialog(open(conv('idle')));
		const link = screen.getByTestId('model-link');
		await key(link, 'ArrowUp');
		const items = await screen.findAllByRole('menuitemradio');
		await waitFor(() => expect(document.activeElement).toBe(items[2]));
	});

	it('Escape closes and returns focus to the link; Tab closes; a click outside closes', async () => {
		dialog(open(conv('idle')));
		const link = screen.getByTestId('model-link');
		await openMenu();
		await key(screen.getByRole('menu'), 'Escape');
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(link);
		await openMenu();
		await key(screen.getByRole('menu'), 'Tab');
		expect(screen.queryByRole('menu')).toBeNull();
		await openMenu();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('a click on the link again closes it, and choosing returns focus to the link', async () => {
		dialog(open(conv('idle')));
		const link = screen.getByTestId('model-link');
		await openMenu();
		await fireEvent.click(link);
		expect(screen.queryByRole('menu')).toBeNull();
		const items = await openMenu();
		await fireEvent.click(items[0]);
		expect(document.activeElement).toBe(link);
	});

	it('brings the opened menu into view', async () => {
		const spy = vi.fn();
		const orig = HTMLElement.prototype.scrollIntoView;
		HTMLElement.prototype.scrollIntoView = spy;
		try {
			dialog(open(conv('idle')));
			await openMenu();
			expect(spy).toHaveBeenCalledWith({ block: 'nearest' });
		} finally {
			HTMLElement.prototype.scrollIntoView = orig;
		}
	});
});

describe('Change model is gone from the Agents dialog (IMM-2790)', () => {
	it('shows no Change model button, whatever the session', () => {
		for (const c of [conv('idle'), conv('idle', { single_reply: true }), conv('failed')]) {
			const ctrl = open(c);
			render(AgentsDialog, { open: true, s: ctrl.session!, ctrl });
			expect(screen.queryByTestId('agents-change-model')).toBeNull();
			expect(screen.queryByRole('button', { name: 'Change model' })).toBeNull();
			cleanup();
		}
	});
});

describe('the Context dialog (IMM-2781, IMM-2790)', () => {
	it('shows the model and image read-only with a hint to the links, and no picker', () => {
		const ctrl = open(conv('idle'));
		render(ContextDialog, { open: true, ctrl, s: ctrl.session! });
		expect(screen.getByTestId('context-model').textContent).toContain('Claude · m-1');
		expect(screen.getByTestId('context-image')).toBeTruthy();
		expect(screen.getByTestId('context-change-hint').textContent).toContain('links under the message field');
		expect(screen.queryByTestId('change-model')).toBeNull();
		expect(screen.queryByTestId('change-image')).toBeNull();
		expect(providersMock).not.toHaveBeenCalled();
	});

	it('gives no hint where the change is not offered', () => {
		for (const c of [conv('idle', { single_reply: true }), conv('failed')]) {
			const ctrl = open(c);
			render(ContextDialog, { open: true, ctrl, s: ctrl.session! });
			expect(screen.queryByTestId('context-change-hint')).toBeNull();
			cleanup();
		}
	});
});
