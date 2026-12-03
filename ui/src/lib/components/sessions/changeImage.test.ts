import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { ApiError, changeSessionImage, listProjectImages, STOCK_IMAGE_ID, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import FollowUpBox from './FollowUpBox.svelte';
import ChangeImage from './ChangeImage.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, changeSessionImage: vi.fn(), listProjectImages: vi.fn(), listProjectProviders: vi.fn().mockResolvedValue({ default: null, providers: [] }) };
});

const changeMock = changeSessionImage as ReturnType<typeof vi.fn>;
const imagesMock = listProjectImages as ReturnType<typeof vi.fn>;

const images = {
	default_image_id: STOCK_IMAGE_ID,
	images: [
		{ id: STOCK_IMAGE_ID, name: 'Stock', builtin: true, default: true, reference: 'r/stock', description: '', allowed_at: '', allowed_by: '' },
		{ id: 'img-py', name: 'python', builtin: false, default: false, reference: 'r/py', description: '', allowed_at: '', allowed_by: '' }
	]
};

function conv(status: string, extra: Partial<Session> = {}): Session {
	return { id: 'c1', title: 'c1', status, provider_id: 'p1', provider_name: 'Claude', model: 'm-1', image_id: STOCK_IMAGE_ID, image_reference: 'r/stock', permission_mode: 'ask', updated_at: '2026-01-01T00:00:00Z', ...extra } as unknown as Session;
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
	await fireEvent.click(screen.getByTestId('image-link'));
	return screen.findAllByRole('menuitemradio');
};

beforeEach(() => {
	changeMock.mockReset();
	imagesMock.mockReset().mockResolvedValue(images);
});
afterEach(() => cleanup());

// IMM-2780: Change image in the Context dialog. happy-dom does no layout, so the phone width is a headless
// browser check, not asserted here.
describe('Change image (IMM-2780, IMM-2790)', () => {
	it('is a link whose text is the current image, and lists the allowed images when opened, the current one marked', async () => {
		dialog(open(conv('idle')));
		expect(screen.getByTestId('image-link').textContent).toBe('Stock');
		expect(imagesMock).not.toHaveBeenCalled();
		const items = await openMenu();
		expect(items.map((o) => `${o.textContent!.trim()}${o.getAttribute('aria-checked') === 'true' ? '*' : ''}`)).toEqual(['Stock*', 'python']);
		expect(imagesMock).toHaveBeenCalledTimes(1);
	});

	it('a session on an image the project no longer allows keeps it in the menu, marked', async () => {
		dialog(open(conv('idle', { image_id: 'img-gone' })));
		const items = await openMenu();
		expect(items.map((o) => `${o.textContent!.trim()}${o.getAttribute('aria-checked') === 'true' ? '*' : ''}`)).toEqual(['An image no longer allowed*', 'Stock', 'python']);
	});

	it('picking an image sends it and the answer replaces the open session, with no confirmation while idle', async () => {
		changeMock.mockResolvedValue({ session: conv('idle', { image_id: 'img-py', image_reference: 'r/py' }), messages: [], view: null });
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		await waitFor(() => expect(changeMock).toHaveBeenCalledTimes(1));
		expect(changeMock.mock.calls[0].slice(1)).toEqual(['proj', 'c1', 'img-py']);
		await waitFor(() => expect(ctrl.session!.session.image_id).toBe('img-py'));
		expect(screen.queryByTestId('image-yes')).toBeNull();
	});

	it('picking the current image sends nothing', async () => {
		dialog(open(conv('idle')));
		await fireEvent.click((await openMenu())[0]);
		expect(changeMock).not.toHaveBeenCalled();
	});

	it('asks first while a turn is running, and Keep running sends nothing', async () => {
		changeMock.mockResolvedValue({ session: conv('idle', { image_id: 'img-py' }), messages: [], view: null });
		const ctrl = open(conv('running'), [{ turn_id: 't1', queued: false, completed_at: null }]);
		ctrl.session!.view = { roots: [], lost: false } as never;
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		expect(screen.getByRole('group', { name: 'Change the image?' }).textContent).toContain('This ends the current turn and any running sub-agents.');
		expect(changeMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('image-keep'));
		expect(changeMock).not.toHaveBeenCalled();
		await fireEvent.click((await openMenu())[1]);
		await fireEvent.click(screen.getByTestId('image-yes'));
		await waitFor(() => expect(changeMock).toHaveBeenCalledTimes(1));
	});

	it('shows the server reason when the change is refused and leaves the session as it was', async () => {
		changeMock.mockRejectedValue(new ApiError(422, 'PUT', { title: 'Unprocessable', detail: 'the project does not allow that harness image' } as never));
		const ctrl = open(conv('idle'));
		dialog(ctrl);
		await fireEvent.click((await openMenu())[1]);
		expect((await screen.findByTestId('image-error')).textContent).toContain('does not allow that harness image');
		expect(ctrl.session!.session.image_id).toBe(STOCK_IMAGE_ID);
		expect(ctrl.changingImage).toBe(false);
	});

	it('is not offered for a single-reply or a failed session', () => {
		for (const c of [conv('idle', { single_reply: true }), conv('failed')]) {
			const ctrl = open(c);
			render(ChangeImage, { ctrl, s: ctrl.session! });
			expect(screen.queryByTestId('change-image')).toBeNull();
			cleanup();
		}
		expect(imagesMock).not.toHaveBeenCalled();
	});

	it('says why the images could not be loaded, in the menu', async () => {
		imagesMock.mockRejectedValue(new ApiError(500, 'GET', { title: 'Internal' } as never));
		dialog(open(conv('idle')));
		await fireEvent.click(screen.getByTestId('image-link'));
		expect((await screen.findByRole('alert')).textContent).toContain('Internal');
	});

	it('Escape closes the menu and returns focus to the link', async () => {
		dialog(open(conv('idle')));
		await openMenu();
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(screen.getByTestId('image-link'));
	});
});
